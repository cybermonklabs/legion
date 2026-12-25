package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsgrant"
)

//go:embed testdata/introspection-active.json
var workloadIdentityTemplate []byte

// WorkloadServer identifies a node's loopback listeners. ControlDir belongs to envoy-node in that
// node's container; cgroup files must be read through it. LogFile is the server's log, which
// envoy-node has the server write (its -log), empty for a server whose log the run cannot read
// (DriverView.ServerLogs). On a native run RouteProxyPorts are, by peer, the ports of the delay
// proxies before the server's cluster port that each peer's routes dial, and AdvertisePort the
// port where nothing listens that the server advertises to its peers (clusterRoutes).
type WorkloadServer struct {
	Name            string
	ClientPort      int
	MonitorPort     int
	ProfPort        int
	ClusterPort     int
	RouteProxyPorts map[string]int
	AdvertisePort   int
	ControlDir      string
	LogFile         string
}

// hostPort is the server's loopback address with port.
func (s WorkloadServer) hostPort(port int) string {
	return net.JoinHostPort(loopbackHost, strconv.Itoa(port))
}

// WorkloadRuntimeOptions replaces process and network boundaries, not the load
// executor or its recorder. Options belong to a context, so parallel attempts do
// not change one another's factories. Nil hooks use the external Job runtime.
// ReloadAuth must wait for every server to finish reloading, not only acknowledge its signal.
type WorkloadRuntimeOptions struct {
	Servers        []WorkloadServer
	Fetch          DigestFetcher
	Build          CommitBuilder
	RepoDir        string
	HTTP           *http.Client
	Command        func(context.Context, string, ...string) *exec.Cmd
	StartCluster   func(context.Context, AuthClusterSpec, []string) error
	ReloadAuth     func(context.Context, AuthClusterSpec) error
	ReadStep       func(context.Context, StepServer, string) ([]byte, error)
	Schedule       func(ResolvedProfile, int64, time.Duration) (Schedule, error)
	NATSController NATSClusterController
	SampleInterval time.Duration
	ReadyTimeout   time.Duration
	// NodeLostAfter is how long a process sample waits for a server's node to answer its
	// read-cgroup before it takes the server's container as lost (defaultNodeLostAfter where 0).
	NodeLostAfter time.Duration
	// ProgressBound is how long the run may write no event part before its progress watch ends it
	// failed (watchProgress); progressBound where 0.
	ProgressBound time.Duration
	// AuditReads, AuditClock and AuditConnect replace the audit run's reads, its clock and its
	// pinned connections. Nil reads each server's monitor and asks VARZ as harness-sys; nil
	// clock is the wall clock; nil connect is ConnectPinnedAuditServer.
	AuditReads   AuditReads
	AuditClock   AuditClock
	AuditConnect func(AuditConnectionConfig, AuditSink) (AuditConn, error)
	// DriveHooks replaces the hooks of a step's drives. Nil builds them over the run's own
	// programs, sessions and NATS.
	DriveHooks *DriveHooks
	// CorpusClient and CorpusBucket read the run's staged corpus. A nil client reads the bucket of
	// the recorder's GCSAttemptStore with its client, where the Job writes its results.
	CorpusClient *StorageClient
	CorpusBucket string
	// SnapshotClient, SnapshotBucket and SnapshotPrefix are where a native run reads its warm
	// phases' snapshots and a snapshot's build writes its archives, SnapshotPrefix being the
	// attempt's folder. A nil client takes the recorder's GCSAttemptStore's client, bucket and
	// prefix.
	SnapshotClient *StorageClient
	SnapshotBucket string
	SnapshotPrefix string
	// HarnessCheckout, PrometheusFetch and PrometheusAddress replace the rule evaluator's
	// boundaries: the harness checkout's top, whose alert rules it renders and whose `promtool` row
	// pins its Prometheus; the fetch of that release; and the loopback address Prometheus listens
	// on. Empty is the top of RepoDir's git checkout, nil is FetchPrometheus's own HTTP client, and
	// empty is the evaluator's default address.
	HarnessCheckout   string
	PrometheusFetch   ArchiveFetch
	PrometheusAddress string
	// SetupHooks run at the run's setup after the registered ones (RegisterSetupHook), in their
	// order: a test's own hooks, which no other run sees. A hook with no name or no function, or
	// whose name another hook of the run has, is refused before the run starts.
	SetupHooks []NamedSetupHook
	// EventBracketHooks run around each event's maker of the run, its end stop's among them, inside
	// the registered ones (RegisterEventBracketHook), as each step's EventContext.BracketHooks: a
	// test's own, which no other run sees.
	EventBracketHooks []EventBracketHook
	// ConnzPageLimit, above 0, is how many connections each page of a driver view's /connz read
	// asks for (DriverView.Connz); 0 asks for connzPageLimit, the monitor's own default.
	ConnzPageLimit int
	// ClusterFolder is a native run's cluster folder (ClusterPrefix), where the launcher writes
	// its reading of production and the Job's admission; nil reads the folder in the bucket of
	// the attempt's own store.
	ClusterFolder ObjectReader
}

type workloadRuntimeKey struct{}

// WithWorkloadRuntimeOptions sets boundaries for one attempt. In-process tests
// still write authorization/configuration, observe JetStream, drive the listener
// protocol, collect required reads and publish through AttemptRecorder.
func WithWorkloadRuntimeOptions(ctx context.Context, options WorkloadRuntimeOptions) context.Context {
	return context.WithValue(ctx, workloadRuntimeKey{}, options)
}

type loadWorkload struct {
	oc            *ObserverContext
	opts          WorkloadRuntimeOptions
	secret        string
	apiToken      string
	webhookSecret string
	auth          AuthClusterSpec
	conn          *nats.Conn
	js            jetstream.JetStream
	legacy        nats.JetStreamContext
	tracker       *OfferedTracker
	ledger        *RecipientLedger
	broker        *BrokerStandIn
	brokerURL     string
	brokerFile    string
	clients       map[string]*listenerclient.Client
	programs      []map[string]any
	routes        []map[string]any
	notRun        []map[string]any
	steps         []StepRecord
	phases        []map[string]any
	events        map[string][]EventRecord
	faults        map[string][]EventRecord
	drives        map[string][]EventRecord
	children      map[string]*ProcessSpool
	resources     map[string]*R3Process
	serverSamples map[string]*serverProcessSample
	consumerReads R3ConsumerReads
	// replicaSamples are each replica container's reads so far, natsSamples each NATS container's,
	// and proxySamples the route-proxies container's (recordContainerWindows), guarded by sampleMu.
	replicaSamples map[string][]replicaSample
	natsSamples    map[string][]replicaSample
	proxySamples   []proxySample
	// listResendAfter is how long after its first send an unanswered CONSUMER.LIST page is sent
	// once more, consumerListResendAfter where zero; only a control of the sampler sets another.
	listResendAfter time.Duration
	answers         []workloadAnswer
	answerID        atomic.Uint64
	answerFile      *os.File
	answerFileMu    sync.Mutex
	answerSpills    sync.WaitGroup
	answerErr       error
	replayParts     []string

	replayAnswerSamples  []float64
	replayAnswerStatuses map[string]int
	replayAnswerCount    int

	// publishAcksMu guards publishAcks, which a margin ladder's publisher appends to beside the
	// schedule's own publishes.
	publishAcksMu  sync.Mutex
	publishAcks    []time.Duration
	fetchTimes     []time.Duration
	lastEvent      *EventContext
	sessions       *workloadSessions // the run's sessions, which carry from step to step (runStep)
	readID         atomic.Uint64
	nodeID         atomic.Uint64
	hz             uint64
	dsn            string
	questionURL    string
	beforeCounters map[string]bool
	audit          *workloadAudit
	corpusDir      string
	replay         *workloadReplay
	evaluator      *workloadEvaluator
	setupHooks     []NamedSetupHook // the run's setup hooks, in the order they run (setupHooksOf)
	setup          []SetupRecord    // the record's setup section: each setup hook that ran
	probeControl   *workloadProbe   // the run's probe and its generations, nil where it names none
	probeTokenFile string           // the probe's bearer file, written at its first generation's start (probeEnv)
	stepSettle     DriverSettle     // the last step's settle, kept for the run's observers (DriverView.Settle)
	labels         *stepLabels      // the values the open step offered of the labels a phase record names, nil in a run of core alone
	// operationUsers is each listener generation's operation user (operationUser) by instance id,
	// in a run that declares them (LoadDriver.operationClients). prepareCluster fills it before the
	// first moment, and nothing changes it after.
	operationUsers    map[string]AuthUserSpec
	sessionIdentities sessionIdentityPool
	// native is a native run's state (workload_native.go), nil for a run on the listener.
	native *nativeWorkload

	// mu guards answers. partMu orders the event parts: it guards part and is held for each
	// WriteEventPart, an upload, so that no upload holds mu while a request waits to record its
	// answer. lastPart is when the last event part was written, in Unix nanoseconds, which the
	// progress watch reads (watchProgress); progress is the current step's (reportProgress).
	mu       sync.Mutex
	partMu   sync.Mutex
	part     int
	lastPart atomic.Int64
	progress stepProgress
	// sampleMu serializes sampleProcesses, which the step's sampler and the replica controller's
	// signals call from two goroutines, and guards children and resources, which it reads, against
	// startProgram's writes on the schedule's goroutine.
	sampleMu sync.Mutex
	// authReloadMu keeps consumer API reads outside authorization reloads, which temporarily
	// remove the account's JetStream API service import.
	authReloadMu sync.Mutex
	// killMu guards killWindow, the open window of a planted server kill, nil where none is open;
	// windowOpens, closed when the next window opens; and jszReading, when each server's /jsz read
	// of the consumer sampler that it has not answered yet began. A kill opens a window on the
	// event's goroutine while the sampler reads it on its own (sampleConsumers).
	killMu      sync.Mutex
	killWindow  *consumerKillWindow
	windowOpens chan struct{}
	jszReading  map[string]time.Time
	// afterKillWindowCut, nil outside tests, runs once a kill window sample has taken its cut, so a
	// test can make a restarted server's /varz answer arrive after the cut and before its read is
	// collected.
	afterKillWindowCut func()
	// jszHTTP is opts.HTTP without its client timeout: a sampler /jsz read waits for the server's
	// answer however long it takes, so the sampler knows when the server stops building it.
	jszHTTP *http.Client
	// recordMu guards what a driver view reads from an observer's goroutine while the run writes
	// it (DriverView.Record): programs, phases, events, faults, drives, consumerReads,
	// lastConsumers, sessions, abandoned and roleSends. Each write holds it for that write alone.
	recordMu      sync.Mutex
	lastConsumers json.RawMessage // the last consumer read, as its consumers line holds it
	// nativePod is a native run's pod, production the launcher's reading of production, natsRoutes
	// each route's round trip as its server's /routez read it (readRoutes), natsReach each reach of
	// the servers' addresses (reachNATSServers), and cluster the record's cluster section, which a
	// native run holds from its start (startNativeCluster) and whose native_jobs the end of the run
	// fills with the launcher's admission record (finishNativeRecord).
	nativePod  NativePod
	production *ProductionSpread
	natsRoutes []NATSRouteRTT
	natsLinks  []NATSLinkRTT
	natsReach  []NATSReach
	cluster    map[string]any
	// abandoned is the sessions the run abandoned at its cut, in a run whose driver is observed,
	// whose records the record so far keeps (recordedSessions); roleSends is each role send such a
	// run made (DriverRecord.RoleSends).
	abandoned *workloadSessions
	roleSends []DriverRoleSend
	// observerMu guards observer, the run's observer connection once an observer opened it
	// (DriverView.ObserverConn), its entry of programs, and whether the run closed it.
	observerMu     sync.Mutex
	observer       *nats.Conn
	observerEntry  map[string]any
	observerClosed bool
	shutdownOnce   sync.Once
	shutdownHooks  *driverHooksRecord
}

// workloadPerson is the person every Dispatch call is made as. Dispatch takes a person's login
// only as an email address.
const workloadPerson = "load-person@example.invalid"

// workloadProject is the Dispatch project the workload seeds and the one project its edge
// listener serves. It is a project key by contracts.ProjectKeyPattern, as the edge's grant
// (natsgrant.Edge) and the listener's ENVOY_EDGE_PROJECTS require.
const workloadProject = "LOAD"

// setWorkloadIdentity sets in h who a workload request to path is made as: workloadPerson on
// Dispatch's API (/api/), else the bearer of token.
func setWorkloadIdentity(h http.Header, path, token string) {
	if strings.HasPrefix(path, "/api/") {
		h.Set("X-Dispatch-User", workloadPerson)
	} else {
		h.Set("Authorization", "Bearer "+token)
	}
}

type workloadTransport struct {
	base http.RoundTripper
	work *loadWorkload
}

func (t workloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") == "" && req.Header.Get("X-Dispatch-User") == "" {
		copy := req.Clone(req.Context())
		setWorkloadIdentity(copy.Header, req.URL.Path, t.work.apiToken)
		req = copy
	}
	roleSend := t.work.offerRequest(req)
	if skipped, _ := req.Context().Value(replayAnswerKey{}).(bool); skipped {
		return t.base.RoundTrip(req)
	}
	kind := ""
	switch {
	case strings.HasSuffix(req.URL.Path, "/messages/send"):
		kind = "send_direct"
	case strings.HasSuffix(req.URL.Path, "/messages/publish"):
		kind = "publish"
	case strings.HasPrefix(req.URL.Path, "/webhook/"):
		kind = "webhook"
	}
	answer := workloadAnswer{Kind: kind, Transport: answerHTTP}
	if kind != "" {
		answer.RequestID = t.work.answerID.Add(1)
		requestAnswerIdentity(req, &answer)
		if kind == "publish" && answer.Topic != nil && strings.Contains(*answer.Topic, ".role.") {
			answer.Kind = "send_role"
		}
	}
	start := time.Now()
	response, err := t.base.RoundTrip(req)
	if kind != "" {
		// The answer's time is taken before the lock, so a wait for the lock never adds to it.
		end := time.Now()
		answer.answered(start, end)
		answer.Status = "transport_error"
		if response != nil {
			answer.Status = strconv.Itoa(response.StatusCode)
		}
		t.work.recordAnswer(answer)
	}
	t.work.roleSendAnswered(roleSend, response)
	return response, err
}

func buildLoadWorkload(ctx context.Context, oc *ObserverContext) (LoadWorkload, error) {
	if oc == nil || oc.Run == nil || oc.Recorder == nil || oc.WorkDir == "" {
		return nil, errors.New("load workload: run, recorder and working directory are required")
	}
	opts, _ := ctx.Value(workloadRuntimeKey{}).(WorkloadRuntimeOptions)
	if len(opts.Servers) == 0 {
		// The Job's servers: job.yaml.tmpl starts each one's envoy-node with its control directory
		// and its log under the work volume, the attempt's work directory; a native run's launcher
		// writes its records to the run's cluster folder.
		for i := range 3 {
			name := fmt.Sprintf("nats-%d", i)
			server := WorkloadServer{Name: name, ClientPort: 14220 + i, MonitorPort: 18220 + i, ProfPort: 16060 + i, ClusterPort: 16220 + i,
				ControlDir: filepath.Join(oc.WorkDir, "control", name), LogFile: filepath.Join(oc.WorkDir, "out", name+".log")}
			if oc.Run.Native != nil {
				server.RouteProxyPorts, server.AdvertisePort = map[string]int{}, routeProxyBasePort+11*i
				for peer := range 3 {
					if peer != i {
						server.RouteProxyPorts[fmt.Sprintf("nats-%d", peer)] = routeProxyBasePort + 10*peer + i
					}
				}
			}
			opts.Servers = append(opts.Servers, server)
		}
		if oc.Run.Native != nil && opts.ClusterFolder == nil {
			store, ok := oc.Recorder.Store.(GCSAttemptStore)
			if !ok || !strings.HasSuffix(store.Prefix, oc.Recorder.PodUID+"/") {
				return nil, errors.New("load workload: a native run reads its launcher's records from the bucket of the attempt's own store, which this attempt has none of")
			}
			store.Prefix = strings.TrimSuffix(store.Prefix, oc.Recorder.PodUID+"/") + clusterFolder + "/"
			opts.ClusterFolder = store
		}
	}
	if opts.ReadyTimeout == 0 {
		opts.ReadyTimeout = 90 * time.Second
	}
	opts.SampleInterval = cmp.Or(opts.SampleInterval, defaultSampleInterval)
	opts.ProgressBound = cmp.Or(opts.ProgressBound, progressBound)
	if opts.Command == nil {
		opts.Command = func(_ context.Context, name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }
	}
	if opts.Schedule == nil {
		opts.Schedule = BuildSchedule
	}
	if opts.Fetch == nil {
		opts.Fetch = CraneExport{}.Fetch
	}
	if opts.RepoDir == "" {
		var err error
		opts.RepoDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	if opts.Build == nil {
		opts.Build = GitBuild{Repo: opts.RepoDir, WorkDir: filepath.Join(oc.WorkDir, "builds"), ServedSeries: oc.Run.watched()}.Build
	}
	hooks, err := setupHooksOf(opts.SetupHooks)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(opts.EventBracketHooks, func(hook EventBracketHook) bool { return hook == nil }); i >= 0 {
		return nil, fmt.Errorf("load workload: event bracket hook %d has no function", i)
	}
	w := newLoadWorkload(oc, opts)
	w.native = newNativeWorkload(oc.Run)
	if w.native != nil {
		w.nativePod = NativePod{Name: os.Getenv("POD_NAME"), UID: oc.Recorder.PodUID, Node: os.Getenv("NODE_NAME"), Job: os.Getenv("JOB_NAME")}
		w.startNativeCluster()
	}
	w.setupHooks = hooks
	w.probeControl = newWorkloadProbe(w)
	for _, target := range []*string{&w.secret, &w.apiToken, &w.webhookSecret} {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, err
		}
		*target = hex.EncodeToString(raw[:])
	}
	client := &http.Client{Timeout: 10 * time.Second}
	if opts.HTTP != nil {
		*client = *opts.HTTP
	}
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = workloadTransport{base: transport, work: w}
	w.opts.HTTP = client
	untimed := *client
	untimed.Timeout = 0
	w.jszHTTP = &untimed
	for _, spec := range oc.Run.Builds {
		w.beforeCounters[spec.Program] = spec.BeforeCounters
	}
	// The normal driver has already built every target and handled A3. A direct
	// caller uses the same BuildProgram path without building a target twice.
	oc.Recorder.mu.Lock()
	results := slices.Clone(oc.Recorder.builds)
	oc.Recorder.mu.Unlock()
	if len(results) == 0 {
		if err := os.MkdirAll(filepath.Join(oc.WorkDir, "builds"), 0o755); err != nil {
			return nil, err
		}
		results = make([]BuildResult, 0, len(oc.Run.Builds))
		for _, spec := range oc.Run.Builds {
			spec.Controls = slices.Clone(spec.Controls)
			for i, control := range spec.Controls {
				if !filepath.IsAbs(control) {
					spec.Controls[i] = filepath.Join(controlsRoot(opts.RepoDir), control)
				}
			}
			result, err := BuildProgram(ctx, spec, filepath.Join(oc.WorkDir, "builds", spec.Program), opts.Fetch, opts.Build)
			if err != nil {
				return nil, err
			}
			results = append(results, result)
		}
		oc.Recorder.RecordBuilds(results)
	}
	for _, result := range results {
		if result.Error != nil {
			return nil, fmt.Errorf("build %s: %s", result.Program, *result.Error)
		}
	}
	return w, nil
}

// defaultSampleInterval is the cadence of the consumer reads and the process samples where the
// runtime options name none.
const defaultSampleInterval = 10 * time.Second

// defaultNodeLostAfter is NodeLostAfter where the runtime options name none. A node answers at its
// next 200 ms poll, and no kill or restart, which can keep it longer, runs beside a sample: both
// hold sampleMu. The driver takes no sampleMu for a replica's kill, which ends within a poll, or
// for its term, which can take the 20-second grace but runs only where no step samples: the
// replicas' start, the end stop and the shutdown evidence.
const defaultNodeLostAfter = 30 * time.Second

// errNodeSilent ends a read-cgroup request that its node did not answer within NodeLostAfter.
var errNodeSilent = errors.New("the node answered no read-cgroup")

// newLoadWorkload is a workload of oc under opts that has done no work: it observed no cluster,
// and each of its collections is empty.
func newLoadWorkload(oc *ObserverContext, opts WorkloadRuntimeOptions) *loadWorkload {
	noGap := 0.0
	w := &loadWorkload{
		oc: oc, opts: opts, tracker: NewOfferedTracker(), ledger: NewRecipientLedger(),
		clients: map[string]*listenerclient.Client{}, children: map[string]*ProcessSpool{},
		resources: map[string]*R3Process{}, events: map[string][]EventRecord{},
		faults: map[string][]EventRecord{}, drives: map[string][]EventRecord{},
		beforeCounters: map[string]bool{}, consumerReads: R3ConsumerReads{IntervalS: opts.SampleInterval.Seconds(), MaxGapS: &noGap},
		programs: []map[string]any{}, routes: []map[string]any{}, notRun: []map[string]any{},
		steps: []StepRecord{}, phases: []map[string]any{}, operationUsers: map[string]AuthUserSpec{},
		answers: make([]workloadAnswer, 0, answerBatchSize),
	}
	if oc != nil && oc.Driver.observed() {
		w.labels = newStepLabels()
	}
	return w
}

// loadSectionsBeforeWork are the load sections of an attempt that ended before its load workload
// began: those of a workload that has done no work, under ctx's runtime options. cluster is null,
// since no cluster was observed, and each collection is empty, since no work of its kind began.
func loadSectionsBeforeWork(ctx context.Context) LoadSections {
	opts, _ := ctx.Value(workloadRuntimeKey{}).(WorkloadRuntimeOptions)
	opts.SampleInterval = cmp.Or(opts.SampleInterval, defaultSampleInterval)
	return newLoadWorkload(nil, opts).sections(nil)
}

func workloadSleep(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type workloadEventLine struct {
	At    time.Time `json:"at"`
	Kind  string    `json:"kind"`
	Value any       `json:"value"`
}

// writePart advances the shared part sequence only after storage succeeds. The caller holds
// partMu, including across all chunks of a replay.
func (w *loadWorkload) writePart(ctx context.Context, lines []json.RawMessage) (ObjectRef, error) {
	ref, err := w.oc.Recorder.WriteEventPart(ctx, w.part, lines)
	if err == nil {
		w.part++
		w.lastPart.Store(time.Now().UnixNano())
	}
	return ref, err
}

func (w *loadWorkload) emit(ctx context.Context, kind string, value any) error {
	line, err := json.Marshal(workloadEventLine{time.Now().UTC(), kind, value})
	if err != nil {
		return err
	}
	w.partMu.Lock()
	defer w.partMu.Unlock()
	_, err = w.writePart(ctx, []json.RawMessage{line})
	return err
}

// readNameReplacer makes a read's path a part of its object's name.
var readNameReplacer = strings.NewReplacer("/", "_", "?", "_", "&", "_")

func (w *loadWorkload) storeRead(ctx context.Context, server, path string, raw []byte) (ObjectRef, error) {
	name := fmt.Sprintf("reads/%06d-%s-%s", w.readID.Add(1), server, readNameReplacer.Replace(path))
	return w.oc.Recorder.Store.InsertOnce(ctx, name, octetStream, raw)
}

func workloadRaw(value any) json.RawMessage {
	// All callers pass structs, maps, slices and finite measured numbers.
	raw, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("load workload record: %v", err))
	}
	return raw
}

func (w *loadWorkload) prepareCluster(ctx context.Context) (map[string]any, error) {
	reservations, err := sessionIdentitiesOf(w.oc.Run)
	if err != nil {
		return nil, err
	}
	includeNOJS := w.oc.Run.Run.Audit != nil && w.oc.Run.Run.Audit.NoJS
	w.auth = AuthClusterSpec{Users: NewHarnessUsers(w.secret, includeNOJS), IncludeNOJS: includeNOJS}
	for _, program := range w.oc.Run.Run.Programs {
		machine := cmp.Or(program.MachineID, "dispatch")
		for i, generation := range program.Generations {
			var user AuthUserSpec
			var err error
			switch {
			case program.Program == programProbe:
				// The probe's connection subscribes its holder session's relay subject and answers
				// each frame there (bus.Dial in package probe's Run), as a session's connection
				// does: its user holds that session's grant (natsgrant.Session). Its sender makes
				// HTTP calls alone, so it has no user.
				id := probeSessionID(generation.InstanceID)
				if err := refuseReserved(reservations, id); err != nil {
					return nil, err
				}
				user, err = NewSessionUser(id, w.secret)
			case program.Edge:
				user, err = NewEdgeGenerationUser(generation.InstanceID, fmt.Sprintf("%s-g%d", machine, i), []string{workloadProject}, w.secret)
			case program.Program == programDispatch:
				user, err = NewDispatchGenerationUser(generation.InstanceID, machine, w.secret)
			default:
				user, err = NewWebhookListenerGenerationUser(generation.InstanceID, machine, w.secret)
			}
			if err != nil {
				return nil, err
			}
			user.Name, user.InboxPrefix = generation.NATSUser, generation.InboxPrefix
			w.auth.Users = append(w.auth.Users, user)
			if program.Program == programListener && w.driver().declaresOperationUsers() {
				operation, err := operationUser(user)
				if err != nil {
					return nil, err
				}
				w.auth.Users = append(w.auth.Users, operation)
				w.operationUsers[generation.InstanceID] = operation
			}
		}
	}
	// The scheduler names sessions deterministically, and so does each source's reservation
	// (sessionIdentityID). Provision every one before any server starts, the sessions events
	// introduce among them, so that no measured phase reloads the authorization to admit a session.
	maxSessions, eventSessions := 0, 0
	for _, phase := range w.oc.Run.Phases {
		for _, profile := range phase.Profiles {
			maxSessions = max(maxSessions, int(profile.Axes.LiveSessions.Value+0.5))
		}
		for _, event := range phase.Events {
			if event.Name == "register" {
				count, err := eventCount(event.Params, "sessions", 1)
				if err != nil {
					return nil, err
				}
				eventSessions += count
			}
		}
	}
	// The schedule's sessions number from 0 (scheduleSessionID), and the events' from 1.
	sessionIDs := make([]string, 0, maxSessions+eventSessions)
	for i := range maxSessions {
		sessionIDs = append(sessionIDs, scheduleSessionID(i))
	}
	for i := range eventSessions {
		sessionIDs = append(sessionIDs, fmt.Sprintf("load-event-%08d", i+1))
	}
	for _, id := range sessionIDs {
		if err := refuseReserved(reservations, id); err != nil {
			return nil, err
		}
	}
	for _, prefix := range slices.Sorted(maps.Keys(reservations)) {
		for n := range reservations[prefix].count {
			sessionIDs = append(sessionIDs, sessionIdentityID(prefix, n+1))
		}
	}
	w.sessionIdentities.prefixes = reservations
	if w.native != nil {
		// A native run's sessions sign as session users of the session account, the absent
		// sessions among them, numbered from 1 (nativeAbsentSessionID).
		_, absent, _ := nativeMaxima(w.oc.Run.Phases, w.native.run.Settings.ContextCap)
		for i := range absent {
			sessionIDs = append(sessionIDs, nativeAbsentSessionID(i+1))
		}
		if err := w.native.prepareUsers(sessionIDs); err != nil {
			return nil, err
		}
	} else {
		for _, id := range sessionIDs {
			user, err := NewSessionUser(id, w.secret)
			if err != nil {
				return nil, err
			}
			w.auth.Users = append(w.auth.Users, user)
		}
	}
	// A run that selects an observer other than core has the observer user, whose grant taps each
	// generation's inbox, its operation user's among them; a core-only run has none.
	if w.driver().observed() {
		var prefixes []string
		for _, program := range w.oc.Run.Run.Programs {
			for _, generation := range program.Generations {
				prefixes = append(prefixes, generation.InboxPrefix)
				if operation, ok := w.operationUsers[generation.InstanceID]; ok {
					prefixes = append(prefixes, operation.InboxPrefix)
				}
			}
		}
		user, err := NewObserverUser(w.secret, prefixes)
		if err != nil {
			return nil, err
		}
		w.auth.Users = append(w.auth.Users, user)
	}
	if w.native != nil && w.opts.ClusterFolder != nil {
		if err := w.readNativeProduction(ctx); err != nil {
			return nil, err
		}
	}
	authDir := filepath.Join(w.oc.WorkDir, "nats", "auth")
	if err := WriteAuthDir(authDir, w.auth); err != nil {
		return nil, err
	}
	var configs []string
	var configBytes []byte
	// Every server's route proxies run in the route-proxies container, which an in-process cluster
	// has none of.
	if w.native != nil && w.opts.StartCluster == nil {
		w.native.routeProxies = filepath.Join(w.oc.WorkDir, "control", routeProxiesContainer)
	}
	for _, server := range w.opts.Servers {
		routes, advertise := w.clusterRoutes(server)
		// The chart describes a cluster. A single-node test keeps its chart
		// render, but never depends on a second node becoming available.
		if len(routes) == 0 {
			routes = []string{"nats://" + server.hostPort(server.ClusterPort)}
		}
		opts := w.auth.ServerOptions(ServerConfigOptions{
			ServerName: server.Name, ClusterName: "envoy-load",
			ClientPort: server.ClientPort, MonitorPort: server.MonitorPort,
			ProfPort: server.ProfPort, ClusterPort: server.ClusterPort,
			StoreDir: nativeStoreDir(w.oc.WorkDir, server.Name), Routes: routes, ClusterAdvertise: advertise,
		}, "auth")
		if w.native != nil {
			opts.NativeAccounts = w.native.accounts
			opts.MaxFileStore = nativeStorage(w.native.run.Settings).MaxFileStoreBytes
		}
		config, err := RenderServerConfig(natsConfTemplate, opts)
		if err != nil {
			return nil, err
		}
		name := filepath.Join(w.oc.WorkDir, "nats", server.Name+".conf")
		if err := os.WriteFile(name, []byte(config), 0o600); err != nil {
			return nil, err
		}
		configs = append(configs, name)
		configBytes = append(configBytes, config...)
		if w.native != nil && w.native.routeProxies != "" {
			if err := writeControlFile(w.native.routeProxies, routeProxyFile(server.Name), workloadRaw(w.routeProxyConfig(server))); err != nil {
				return nil, err
			}
		}
	}
	if w.native != nil {
		if err := w.checkNATSVersion(ctx); err != nil {
			return nil, err
		}
	}
	if w.opts.StartCluster != nil {
		if err := w.opts.StartCluster(ctx, w.auth, configs); err != nil {
			return nil, err
		}
	}
	ready := filepath.Join(w.oc.WorkDir, "bin", "ready")
	if err := os.MkdirAll(filepath.Dir(ready), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(ready, nil, 0o644); err != nil {
		return nil, err
	}
	readyCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	accounts := []map[string]any{}
	for _, name := range w.auth.Accounts() {
		accounts = append(accounts, map[string]any{"name": name, "jetstream": name == AccountENVOY})
	}
	if w.native != nil {
		for _, account := range nativeaccounts.StoreAccounts {
			accounts = append(accounts, map[string]any{"name": account, "jetstream": true})
		}
		for _, account := range []string{nativeaccounts.FanoutAccount, nativeaccounts.RoleAccount, nativeaccounts.ServingAccount, nativeaccounts.SessionAccount} {
			accounts = append(accounts, map[string]any{"name": account, "jetstream": false})
		}
	}
	// cluster is what preparation observed: nil until a server answers, then each server that
	// answered, and the stream once its read is stored, and on a native run the section it held
	// from its start. An error from there on answers it as well, so the record keeps what the cut
	// or the failure left.
	var cluster map[string]any
	servers := []map[string]any{}
	ids := map[string]bool{}
	for _, server := range w.opts.Servers {
		var connection *nats.Conn
		var err error
		for {
			connection, err = nats.Connect("nats://"+server.hostPort(server.ClientPort),
				nats.UserInfo(HarnessAdminUser, w.secret), nats.Name(HarnessAdminUser),
				nats.CustomInboxPrefix(harnessAdminInboxPrefix), nats.Timeout(time.Second), nats.NoReconnect())
			if err == nil {
				break
			}
			if sleepErr := workloadSleep(readyCtx, 100*time.Millisecond); sleepErr != nil {
				return cluster, fmt.Errorf("load cluster: connect %s on port %d: %w (last: %v)", server.Name, server.ClientPort, sleepErr, err)
			}
		}
		id := connection.ConnectedServerId()
		if id == "" || ids[id] {
			connection.Close()
			return cluster, errors.New("load cluster: servers do not have distinct identities")
		}
		ids[id] = true
		servers = append(servers, map[string]any{"name": server.Name, "server_id": id,
			"client_port": server.ClientPort, "monitor_port": server.MonitorPort, "prof_port": server.ProfPort})
		if cluster == nil {
			cluster = w.nativeCluster()
			if cluster == nil {
				cluster = map[string]any{}
			}
			cluster["chart_archive"], cluster["config_sha256"], cluster["accounts"], cluster["streams"] = natsChartArchive, sha256Hex(configBytes), accounts, []any{}
		}
		cluster["nats_server_version"], cluster["servers"] = connection.ConnectedServerVersion(), servers
		if server.Name == w.oc.Run.Run.ObserverServer || (w.oc.Run.Run.ObserverServer == "" && w.conn == nil) {
			w.conn = connection
		} else {
			connection.Close()
		}
	}
	if w.conn == nil {
		return cluster, errors.New("load cluster: observer_server is not a configured server")
	}
	if w.native != nil {
		if err := w.provisionNative(readyCtx, cluster); err != nil {
			return cluster, err
		}
	}
	w.js, err = jetstream.New(w.conn)
	if err != nil {
		return cluster, err
	}
	w.legacy, err = w.conn.JetStream(nats.MaxWait(5 * time.Second))
	if err != nil {
		return cluster, err
	}
	var stream jetstream.Stream
	readStarted := time.Now().UTC()
	for {
		attemptCtx, attemptCancel := context.WithTimeout(readyCtx, 5*time.Second)
		if w.native != nil {
			stream, err = w.js.Stream(attemptCtx, bus.Stream)
		} else {
			stream, err = w.js.CreateOrUpdateStream(attemptCtx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: append(bus.StreamCarriedSubjects(), "notifications.load.>"), Replicas: len(w.opts.Servers),
				Storage: jetstream.FileStorage, Retention: jetstream.LimitsPolicy,
			})
		}
		attemptCancel()
		if err == nil {
			break
		}
		if sleepErr := workloadSleep(readyCtx, 200*time.Millisecond); sleepErr != nil {
			return cluster, fmt.Errorf("load cluster: create stream %s: %w (last: %v)", bus.Stream, sleepErr, err)
		}
	}
	info, err := stream.Info(readyCtx)
	if err != nil {
		return cluster, err
	}
	if info.Config.Replicas != len(w.opts.Servers) {
		return cluster, errors.New("load cluster: notification stream has the wrong replica count")
	}
	readEnded := time.Now().UTC()
	ref, err := w.storeRead(ctx, "cluster", "stream-info.json", workloadRaw(info))
	if err != nil {
		return cluster, err
	}
	cluster["streams"] = []any{map[string]any{"name": bus.Stream, "replicas": info.Config.Replicas,
		"read": TimedRead{StartedAt: readStarted, CompletedAt: &readEnded, Object: &ref}}}
	// No listener creates a bucket it copies (bus.CopiedBuckets): a deployment's operator makes
	// them with `envoy-infra buckets`, so the harness makes them here, before any program starts.
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := bus.CreateCopiedBucket(readyCtx, w.conn, w.legacy, bucket, len(w.opts.Servers)); err != nil {
			return cluster, fmt.Errorf("load cluster: create bucket %s: %w", bucket, err)
		}
	}
	if w.labels != nil {
		w.tracker.onEnvelope = w.offerStored
	}
	if err := w.tracker.ObserveStream(ctx, w.js, bus.Stream); err != nil {
		return cluster, err
	}
	return cluster, nil
}

// natsURL is the client URL of server with user's credentials.
func (w *loadWorkload) natsURL(server WorkloadServer, user string) string {
	address := url.URL{Scheme: "nats", Host: server.hostPort(server.ClientPort), User: url.UserPassword(user, w.secret)}
	return address.String()
}

func (w *loadWorkload) natsURLs(user string) string {
	urls := make([]string, 0, len(w.opts.Servers))
	for _, server := range w.opts.Servers {
		urls = append(urls, w.natsURL(server, user))
	}
	return strings.Join(urls, ",")
}

// connectSession connects session id to the run's servers as its own user, which prepareCluster
// made before any server started. An id with no user is refused: no other user holds its
// session's grant (natsgrant.Session).
func (w *loadWorkload) connectSession(id string) (*nats.Conn, error) {
	user, ok := w.auth.User("session-" + id)
	if !ok {
		return nil, fmt.Errorf("load workload: no authorization for session %s", id)
	}
	return nats.Connect(w.natsURLs(user.Name), nats.Name(sessionConnectionName(id)), nats.Timeout(5*time.Second))
}

// applyAuth makes next the cluster's authorization: it writes next's files and waits for every
// server to finish reloading before another consumer sample can use its JetStream API import.
func (w *loadWorkload) applyAuth(ctx context.Context, next AuthClusterSpec) error {
	w.authReloadMu.Lock()
	defer w.authReloadMu.Unlock()
	if err := WriteAuthDir(filepath.Join(w.oc.WorkDir, "nats", "auth"), next); err != nil {
		return err
	}
	w.auth = next
	if w.opts.ReloadAuth != nil {
		return w.opts.ReloadAuth(ctx, next)
	}
	for _, server := range w.opts.Servers {
		before, err := w.serverConfigLoadTime(ctx, server)
		if err != nil {
			return err
		}
		if _, err := w.node(ctx, server.Name, "reload"); err != nil {
			return err
		}
		// envoy-node acknowledges SIGHUP, not completion. NATS advances config_load_time only
		// after restoring the account's implicit JetStream API import.
		for {
			after, err := w.serverConfigLoadTime(ctx, server)
			if err != nil {
				return err
			}
			if after.After(before) {
				break
			}
			if err := workloadSleep(ctx, 20*time.Millisecond); err != nil {
				return fmt.Errorf("load cluster: wait for %s authorization reload: %w", server.Name, err)
			}
		}
	}
	return nil
}

// serverConfigLoadTime reads the completion time of server's last configuration load from NATS,
// not from the step's replaceable measurement reads.
func (w *loadWorkload) serverConfigLoadTime(ctx context.Context, server WorkloadServer) (time.Time, error) {
	raw, err := w.monitorRead(ctx, server, "/varz")
	if err != nil {
		return time.Time{}, fmt.Errorf("load cluster: read %s configuration load time: %w", server.Name, err)
	}
	var config struct {
		LoadedAt time.Time `json:"config_load_time"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return time.Time{}, fmt.Errorf("load cluster: read %s configuration load time: %w", server.Name, err)
	}
	if config.LoadedAt.IsZero() {
		return time.Time{}, fmt.Errorf("load cluster: %s has no configuration load time", server.Name)
	}
	return config.LoadedAt, nil
}

func (w *loadWorkload) startBroker() (*http.Server, net.Listener, error) {
	var err error
	var template oauthwire.Introspection
	if err := json.Unmarshal(workloadIdentityTemplate, &template); err != nil {
		return nil, nil, err
	}
	identities := map[string]oauthwire.Introspection{}
	for _, user := range w.auth.Users {
		if user.Program != ProgramSession {
			continue
		}
		identity, err := IdentityAs(template, user.InstanceID, template.Thumbprint, time.Now().Add(24*time.Hour))
		if err != nil {
			return nil, nil, err
		}
		identities[user.InstanceID] = identity
	}
	projects, repositories := []string{workloadProject}, []string{"example/load"}
	if w.native != nil {
		// fanoutproto's partition-0 authority writer reads each of its projects' repositories
		// here, as Cipher's: each GitHub audience's, whose events every context follows by the plan.
		projects = nativeFanoutProjects(w.native.run.Settings.ContextCap)
		_, _, audiences := nativeMaxima(w.oc.Run.Phases, w.native.run.Settings.ContextCap)
		repositories = append(repositories, audiences...)
	}
	projectRepos := make(map[string][]string, len(projects))
	for _, project := range projects {
		projectRepos[project] = repositories
	}
	if w.native != nil {
		w.native.ledger = newNativeLedger(projectRepos)
	}
	w.broker, err = NewBrokerStandIn(BrokerStandInConfig{BearerToken: w.apiToken, Identities: identities, ProjectRepos: projectRepos, PublicProjects: projects})
	if err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	server := &http.Server{Handler: w.broker, ReadHeaderTimeout: 5 * time.Second}
	w.brokerURL = "http://" + listener.Addr().String()
	w.brokerFile = filepath.Join(w.oc.WorkDir, "broker-bearer")
	if err := os.WriteFile(w.brokerFile, []byte(w.apiToken), 0o600); err != nil {
		_ = listener.Close()
		return nil, nil, err
	}
	go func() { _ = server.Serve(listener) }()
	return server, listener, nil
}

func workloadEnv(base []string, values map[string]string) []string {
	result := make([]string, 0, len(base)+len(values))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[key]; !replaced {
			result = append(result, entry)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		result = append(result, key+"="+values[key])
	}
	return result
}

// startProgram starts generation of program, a listener or Dispatch, with the run's identities,
// secrets and resources for it, then its build's settings, and records it (launch). The probe
// starts through its control (workloadProbe.StartNext). In a run that selects an observer other
// than core, each generation of the listener's observation build (observationBuildTag) gets
// listenerObservationAddrSetting at 127.0.0.1:0, as the probe's gets its control address
// (probeEnv): it binds a free loopback port and names it in its log line `observation control
// listening`, field addr, which an observer reads from the generation's spool
// (DriverGeneration.Spool). Every other listener build refuses that setting at its start, so no
// other listener gets it, the harness's own environment's left out. An edge generation gets none
// of the settings an edge refuses to start beside (edgeRefuses), from the run's values, its
// build's settings or the harness's own environment, and none of a webhook app's. A listener
// generation whose NATS path an observer interposed in starts with the interposition's answer as
// its NATS addresses, and does not start where the interposition failed (interposeNATS); its
// entry of the program map names the answer, and its operation user where it has one
// (operationUsers).
func (w *loadWorkload) startProgram(ctx context.Context, program RunProgram, generation RunGeneration) (ReplicaProcess, error) {
	host, port, err := net.SplitHostPort(generation.Address)
	if err != nil {
		return ReplicaProcess{}, err
	}
	user, ok := w.auth.User(generation.NATSUser)
	if !ok {
		return ReplicaProcess{}, fmt.Errorf("load workload: no generation user for %s", generation.InstanceID)
	}
	env := map[string]string{
		"ENVOY_MACHINE_ID": user.MachineID, "ENVOY_INSTANCE_ID": generation.InstanceID,
		"ENVOY_INBOX_PREFIX": generation.InboxPrefix, "DISPATCH_NATS_INBOX_PREFIX": generation.InboxPrefix,
		"NATS_URLS": w.natsURLs(generation.NATSUser), "ENVOY_NATS_URLS": w.natsURLs(generation.NATSUser),
		"ENVOY_NATS_REPLICAS": strconv.Itoa(len(w.opts.Servers)), "ENVOY_API_TOKEN": w.apiToken,
		"ENVOY_LISTEN_HOST": host, "PORT": port, "ENVOY_PROFILE_PORT": "0",
		"ENVOY_WEBHOOKS": "github,slack", "ENVOY_GITHUB_WEBHOOK_SECRET": w.webhookSecret,
		"ENVOY_SLACK_SIGNING_SECRET": w.webhookSecret, "ENVOY_VERDICT_APP_ID": "1", "ENVOY_REVIEWER_APP_ID": "1",
		"ENVOY_AGENT_SECRETS_URL": w.brokerURL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": w.brokerFile,
		"ENVOY_PUBLIC_URL":     "http://" + generation.Address,
		"DISPATCH_LISTEN_HOST": host, "DISPATCH_PORT": port, "DATABASE_URL": w.dsn,
		"DISPATCH_AGENT_TOKEN": w.apiToken, "DISPATCH_IDENTITY": "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_SIGNING_KEY": w.secret,
		"DISPATCH_PROJECT_OWNER_FALLBACK": workloadPerson,
		"ENVOY_TOKEN":                     w.apiToken, "HOME": w.home(generation),
	}
	for _, target := range w.oc.Run.Builds {
		if target.Program != program.Program {
			continue
		}
		maps.Copy(env, target.Settings)
		if program.Program == programListener && !target.BeforeCounters {
			env[cmp.Or(target.RelayLogSetting, "ENVOY_RELAY_LOG")] = "1"
		}
		if program.Program == programListener && w.driver().observed() && slices.Contains(target.Tags, observationBuildTag) {
			env[listenerObservationAddrSetting] = "127.0.0.1:0"
		}
	}
	if program.Edge {
		maps.DeleteFunc(env, func(key, _ string) bool {
			return edgeRefuses(key) || key == "ENVOY_REVIEWER_APP_ID" || key == "ENVOY_VERDICT_APP_ID"
		})
		env["ENVOY_EDGE_PROJECTS"] = workloadProject
	}
	for _, existing := range w.oc.Run.Run.Programs {
		if existing.Program == programListener && !existing.Edge && len(existing.Generations) > 0 {
			env["ENVOY_URL"] = "http://" + existing.Generations[0].Address
			break
		}
	}
	base, fields := os.Environ(), map[string]any{"mode": program.Mode, "machine_id": user.MachineID, "edge": program.Edge}
	if program.Program == programListener {
		base = slices.DeleteFunc(base, func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return key == listenerObservationAddrSetting || program.Edge && edgeRefuses(key)
		})
		urls, interposed, err := w.interposeNATS(ctx, program, generation)
		if err != nil {
			return ReplicaProcess{}, err
		}
		if interposed != "" {
			env["NATS_URLS"], env["ENVOY_NATS_URLS"], fields["interposed_nats_url"] = urls, urls, interposed
		}
		if operation, ok := w.operationUsers[generation.InstanceID]; ok {
			fields["operation_client"] = map[string]any{"nats_user": operation.Name, "inbox_prefix": operation.InboxPrefix}
		}
	}
	w.clients[generation.InstanceID] = &listenerclient.Client{URL: "http://" + generation.Address, Token: w.apiToken, HTTP: w.opts.HTTP}
	if program.Program == programDispatch {
		w.questionURL = "http://" + generation.Address
	}
	replica, child, err := w.launch(ctx, program, generation, base, env, fields, nil)
	if child != nil && program.Program == programListener {
		w.labels.started(generation.InstanceID, strings.TrimSpace(env["ENVOY_MACHINE_ID"]))
	}
	return replica, err
}

// edgeRefuses reports whether an edge listener refuses to start beside the setting name, as
// cmd/listener's validateEdgeMode does: the shared token, Dispatch's principal, every
// identity-token setting (ENVOY_OIDC_*), the webhooks and their secrets, since an edge admits a
// broker token alone and serves no webhook. cmd/listener is package main, which no other package
// imports, so the harness holds its own copy of the rule.
func edgeRefuses(name string) bool {
	switch name {
	case "ENVOY_API_TOKEN", "ENVOY_DISPATCH_PRINCIPAL", "ENVOY_WEBHOOKS", "ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET":
		return true
	}
	return strings.HasPrefix(name, "ENVOY_OIDC_")
}

// interposeNATS asks the observer's listener NATS interposition (LoadDriver.InterposeListenerNATS),
// where the run has one, for the NATS address of generation of program, a listener, before its
// start: it calls the interposition with the generation and the generation's user and password at
// the run's observer server, which no event stops, and answers urls, the answer, one NATS URL, and
// interposed, that URL without its user and password, which the generation's entry of the program
// map names. Both are empty in a run with no interposition. An interposition that fails, or answers
// no NATS URL with a host, is an error naming the generation, which is then not started; the error
// never quotes the answer, which holds the password.
func (w *loadWorkload) interposeNATS(ctx context.Context, program RunProgram, generation RunGeneration) (urls, interposed string, err error) {
	observer, interpose := w.driver().interposition()
	if interpose == nil {
		return "", "", nil
	}
	server, err := w.server(w.oc.Run.Run.ObserverServer)
	if err != nil {
		return "", "", err
	}
	g := DriverGeneration{Program: program.Program, InstanceID: generation.InstanceID, MachineID: program.MachineID, Edge: program.Edge,
		Address: generation.Address, InboxPrefix: generation.InboxPrefix, NATSUser: generation.NATSUser}
	answer, err := interpose(ctx, g, w.natsURL(server, generation.NATSUser))
	if err != nil {
		return "", "", fmt.Errorf("load workload: listener generation %s is not started: observer %s's NATS interposition failed: %w", generation.InstanceID, observer, err)
	}
	address, err := url.Parse(answer)
	if err != nil || address.Host == "" || strings.Contains(answer, ",") {
		return "", "", fmt.Errorf("load workload: listener generation %s is not started: observer %s's NATS interposition answered no one NATS URL with a host", generation.InstanceID, observer)
	}
	address.User = nil
	return answer, address.String(), nil
}

// home is the HOME of generation's process: a directory of its own under the work directory.
func (w *loadWorkload) home(generation RunGeneration) string {
	return filepath.Join(w.oc.WorkDir, "home-"+generation.InstanceID)
}

// launch starts generation of program as a child of the attempt, its output spooled and its
// resources sampled (sampleProcesses), from the work directory, with values over base
// (workloadEnv), values' HOME made. It appends the generation's entry of programs, with fields
// (recordProgram). Once the generation is ready (waitProgram), ready, where not nil, reads the
// generation's child and the fields it answers join the entry, an error of its own failing the
// start; then launch writes that entry as a process_start line.
func (w *loadWorkload) launch(ctx context.Context, program RunProgram, generation RunGeneration, base []string, values map[string]string, fields map[string]any, ready func(*ProcessSpool) (map[string]any, error)) (ReplicaProcess, *ProcessSpool, error) {
	if err := os.MkdirAll(values["HOME"], 0o700); err != nil {
		return ReplicaProcess{}, nil, err
	}
	cmd := w.opts.Command(ctx, filepath.Join(w.oc.WorkDir, "builds", program.Program))
	cmd.Env = workloadEnv(base, values)
	cmd.Dir = w.oc.WorkDir
	started := time.Now().UTC()
	child, err := w.oc.Recorder.StartChild(context.WithoutCancel(ctx), program.Program, generation.InstanceID, cmd)
	if err != nil {
		return ReplicaProcess{}, nil, err
	}
	// A replacement starts on the schedule's goroutine while the sampler reads these maps.
	w.sampleMu.Lock()
	w.children[generation.InstanceID] = child
	w.resources[generation.InstanceID] = &R3Process{Name: generation.InstanceID, Kind: "program", InstanceID: &generation.InstanceID, MemorySource: "rss"}
	w.sampleMu.Unlock()
	entry := w.recordProgram(program, generation, child.PID(), started, fields)
	replica := ReplicaProcess{MachineID: program.MachineID, InstanceID: generation.InstanceID, Address: generation.Address, InboxPrefix: generation.InboxPrefix}
	if err := w.waitProgram(ctx, replica, program.Program); err != nil {
		return replica, child, err
	}
	if ready != nil {
		readied, err := ready(child)
		if err != nil {
			return replica, child, err
		}
		w.recordMu.Lock()
		maps.Copy(entry, readied)
		w.recordMu.Unlock()
	}
	return replica, child, w.emit(ctx, "process_start", entry)
}

// recordProgram appends generation of program's entry of programs, started at started as pid: its
// identities, process, build and connection names, with fields, which its program records beside
// them. A program whose fields give no mode or machine id, as a fanoutproto replica's do not, has
// each null. It answers the entry, which a later write changes under recordMu.
func (w *loadWorkload) recordProgram(program RunProgram, generation RunGeneration, pid int, started time.Time, fields map[string]any) map[string]any {
	entry := map[string]any{
		"program": program.Program, "mode": nil, "measured": true, "instance_id": generation.InstanceID, "machine_id": nil,
		"address": generation.Address, "inbox_prefix": generation.InboxPrefix, "nats_user": generation.NATSUser,
		"account": AccountENVOY, "pid": pid, "started_at": started, "ended_at": nil,
		"build": program.Program, "r7_process_id": nil, "connection_names": []string{programConnectionName(program, generation)},
	}
	maps.Copy(entry, fields)
	w.recordMu.Lock()
	w.programs = append(w.programs, entry)
	w.recordMu.Unlock()
	return entry
}

// waitProgram waits until replica, a generation of program, is ready, within the ready timeout: a
// listener once its /readyz answers 2xx (its /v1 is then read, for replacement evidence),
// Dispatch once its /healthz answers ok with NATS, and the probe once its /metrics answers 200,
// since it serves no /readyz. A generation whose process ends first fails the wait, naming it.
func (w *loadWorkload) waitProgram(ctx context.Context, replica ReplicaProcess, program string) error {
	readyCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	path := "/readyz"
	switch program {
	case programDispatch:
		path = "/healthz"
	case programProbe:
		path = metricsPath
	}
	for {
		if child := w.children[replica.InstanceID]; child != nil {
			select {
			case <-child.Done():
				return fmt.Errorf("program %s %s ended before readiness: %s", program, replica.InstanceID, workloadRaw(child.Output().WaitResult))
			default:
			}
		}
		req, err := http.NewRequestWithContext(readyCtx, http.MethodGet, "http://"+replica.Address+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+w.apiToken)
		response, err := w.opts.HTTP.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			switch {
			case readErr != nil:
			case program == programProbe:
				if response.StatusCode == http.StatusOK {
					return nil
				}
			case response.StatusCode/100 != 2:
			case program == programDispatch:
				var health struct {
					OK   bool `json:"ok"`
					NATS bool `json:"nats"`
				}
				if json.Unmarshal(body, &health) == nil && health.OK && health.NATS {
					return nil
				}
			default:
				// /v1 itself intentionally answers 404, even on a ready
				// listener. Read it for replacement evidence, but use
				// /readyz rather than its status as the readiness gate.
				v1, err := http.NewRequestWithContext(readyCtx, http.MethodGet, "http://"+replica.Address+"/v1", nil)
				if err != nil {
					return err
				}
				answer, err := w.opts.HTTP.Do(v1)
				if err != nil {
					return err
				}
				_, readErr := io.Copy(io.Discard, answer.Body)
				return errors.Join(readErr, answer.Body.Close())
			}
		}
		if err := workloadSleep(readyCtx, 100*time.Millisecond); err != nil {
			return fmt.Errorf("program %s %s readiness: %w", program, replica.InstanceID, err)
		}
	}
}

// probeRole is the role every probe generation claims: the workload project's role probe, which
// contracts.RoleClaimOf reads as the role probe working for that project. One role for every
// generation lets the claim pass from one generation to the next, as a session's role passes when
// its process is replaced.
const probeRole = workloadProject + ".probe"

// probeConnectionName is the name of every probe generation's NATS connection before the build
// suffix internal/bus adds: package probe's Run dials as envoy-probe (bus.Dial).
const probeConnectionName = "envoy-probe"

// probeSessionID is the session a probe generation registers, holds probeRole in and receives
// every probe message on: probe-<instance id>.
func probeSessionID(instanceID string) string { return "probe-" + instanceID }

// probeSenderID is the second session a probe generation registers and sends each message as:
// probe-<instance id>-sender.
func probeSenderID(instanceID string) string { return probeSessionID(instanceID) + "-sender" }

// probeSessionsValid reports whether both sessions of the probe generation instanceID can be
// named: each is one subject token a grant names (natsgrant.SessionToken) and a session consumer
// can be named for (bus.SessionConsumerName), which the probe requires at its start.
func probeSessionsValid(instanceID string) bool {
	for _, id := range []string{probeSessionID(instanceID), probeSenderID(instanceID)} {
		if _, ok := bus.SessionConsumerName(id); !ok || !natsgrant.SessionToken(id) {
			return false
		}
	}
	return true
}

// probeResourceSettings are the probe's settings that each name a resource of the run: the driver
// sets them on every probe generation (probeEnv), and a probe build sets none of them
// (runCheck.probeBuildSettings).
var probeResourceSettings = []string{
	probe.ListenerURLSetting, probe.NATSURLsSetting, probe.MetricsAddrSetting, probe.ControlAddrSetting,
	probe.TokenFileSetting, probe.SessionSetting, probe.SenderSetting, probe.RoleSetting,
}

// probeTimingSettings are the probe's own settings, which a probe build may set: its timing.
var probeTimingSettings = []string{probe.IntervalSetting, probe.ReceiptBoundSetting}

// ProbeGeneration is one generation of the run's probe (program probe): its instance id; the
// address its /metrics answers on, the generation's address in the run file; the loopback address
// its observation build's control server bound, as the probe's listening line names it, empty for
// any other build; the sessions and the role the run made for it; its process's output spool,
// whose stdout holds the probe's lines (cmd/envoy-probe/README.md, "Standard output") and which
// Snapshot reads while it runs; when its process started; and when it ended, nil while it runs.
type ProbeGeneration struct {
	InstanceID     string
	MetricsAddress string
	ControlAddress string
	SessionID      string
	SenderID       string
	Role           string
	Spool          *ProcessSpool
	StartedAt      time.Time
	EndedAt        *time.Time
}

// ProbeControl is the run's probe as a maker or a hook controls it (EventContext.Probe). The run
// starts the probe's first generation itself, after the setup hooks and before the rule
// evaluator, and stops the generation that still runs at its end, with SIGTERM, as it stops
// Dispatch. A generation is never started again once it ended: the next to start is the run
// file's next generation, with its own address, NATS user and inbox prefix.
type ProbeControl interface {
	// Current is the generation that runs, and false where none does.
	Current() (ProbeGeneration, bool)
	// Generations is each generation the run started, in the order it started them.
	Generations() []ProbeGeneration
	// Kill sends the running generation SIGKILL, awaits its exit and both its output streams'
	// EOFs, and records its end: its entry of programs' ended_at and a process_end line. It refuses
	// where no generation runs.
	Kill(ctx context.Context) (ProbeGeneration, error)
	// StartNext starts the run file's next probe generation, waits until its /metrics answers 200
	// and records its start, as the run records its first's. It refuses where the run file names no
	// generation the run has not started, and while a generation runs.
	StartNext(ctx context.Context) (ProbeGeneration, error)
}

// workloadProbe is the run's ProbeControl: the run file's probe program and each generation of it
// the run started. mu orders the control's calls, the run's start of the first generation and a
// maker's calls on the schedule's goroutine, and guards generations.
type workloadProbe struct {
	work    *loadWorkload
	program RunProgram

	mu          sync.Mutex
	generations []ProbeGeneration
}

// newWorkloadProbe is the probe control of w's run, nil where its run file names no probe.
func newWorkloadProbe(w *loadWorkload) *workloadProbe {
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programProbe {
			return &workloadProbe{work: w, program: program}
		}
	}
	return nil
}

func (p *workloadProbe) Current() (ProbeGeneration, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current()
}

func (p *workloadProbe) Generations() []ProbeGeneration {
	p.mu.Lock()
	defer p.mu.Unlock()
	generations := make([]ProbeGeneration, len(p.generations))
	for i := range p.generations {
		generations[i] = p.observed(i)
	}
	return generations
}

// current is the last generation started while its process runs; the caller holds mu.
func (p *workloadProbe) current() (ProbeGeneration, bool) {
	if n := len(p.generations); n > 0 {
		if g := p.observed(n - 1); g.EndedAt == nil {
			return g, true
		}
	}
	return ProbeGeneration{}, false
}

// observed is a copy of generation i, its end set where its process ended of itself since the
// last read: its Wait result's time. The caller holds mu.
func (p *workloadProbe) observed(i int) ProbeGeneration {
	g := &p.generations[i]
	if g.EndedAt == nil {
		select {
		case <-g.Spool.Done():
			if result := g.Spool.Output().WaitResult; result != nil {
				g.EndedAt = new(result.At)
			}
		default:
		}
	}
	observed := *g
	if g.EndedAt != nil {
		observed.EndedAt = new(*g.EndedAt)
	}
	return observed
}

func (p *workloadProbe) Kill(ctx context.Context) (ProbeGeneration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g, ok := p.current()
	if !ok {
		return ProbeGeneration{}, errors.New("probe control: no probe generation runs, so none is killed")
	}
	// The listener replica kill's own steps: a process sample, SIGKILL, then the Wait result with
	// both EOFs, which records the generation's end in its entry of programs (workloadReplicas).
	replicas, replica := workloadReplicas{work: p.work}, ReplicaProcess{InstanceID: g.InstanceID, Address: g.MetricsAddress}
	if err := replicas.SIGKILL(ctx, replica); err != nil {
		return g, fmt.Errorf("probe control: SIGKILL probe generation %s: %w", g.InstanceID, err)
	}
	signaled := time.Now().UTC()
	wait, err := replicas.Wait(ctx, replica)
	if err != nil {
		return g, fmt.Errorf("probe control: await probe generation %s: %w", g.InstanceID, err)
	}
	g = p.observed(len(p.generations) - 1)
	err = p.work.emit(ctx, "process_end", map[string]any{
		"program": programProbe, "instance_id": g.InstanceID, "signal": "SIGKILL", "signaled_at": signaled,
		"ended_at": *g.EndedAt, "wait": wait,
	})
	if !wait.StdoutEOF || !wait.StderrEOF {
		err = errors.Join(err, fmt.Errorf("probe control: probe generation %s exited without both output EOFs", g.InstanceID))
	}
	return g, err
}

func (p *workloadProbe) StartNext(ctx context.Context) (ProbeGeneration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := len(p.generations)
	if next == len(p.program.Generations) {
		return ProbeGeneration{}, fmt.Errorf("probe control: no probe generation is left to start: the run file names %d, and each has started", next)
	}
	if g, ok := p.current(); ok {
		return ProbeGeneration{}, fmt.Errorf("probe control: probe generation %s still runs; kill it before the next starts", g.InstanceID)
	}
	generation := p.program.Generations[next]
	g := ProbeGeneration{InstanceID: generation.InstanceID, MetricsAddress: generation.Address, Role: probeRole,
		SessionID: probeSessionID(generation.InstanceID), SenderID: probeSenderID(generation.InstanceID)}
	base, values, err := p.work.probeEnv(&g, generation)
	if err != nil {
		return ProbeGeneration{}, err
	}
	// An observation build binds its control server on a port of its own choosing (probeEnv) and
	// names the address in its output, read once the generation is ready.
	var ready func(*ProcessSpool) (map[string]any, error)
	if values[probe.ControlAddrSetting] != "" {
		ready = func(child *ProcessSpool) (map[string]any, error) {
			address, err := p.work.probeControlAddress(ctx, generation.InstanceID, child)
			if err != nil {
				return nil, err
			}
			g.ControlAddress = address
			return map[string]any{"control_address": address}, nil
		}
	}
	_, child, err := p.work.launch(ctx, p.program, generation, base, values, map[string]any{
		"mode": nil, "machine_id": nil, "edge": false,
		"session_id": g.SessionID, "sender_id": g.SenderID, "role": g.Role, "control_address": nil,
	}, ready)
	if child != nil {
		// A generation that started is one of the run's, ready or not, and never starts again.
		g.Spool, g.StartedAt = child, child.Output().StartedAt
		p.generations = append(p.generations, g)
	}
	return g, err
}

// probeEnv is the environment of g, a generation of the probe whose run-file entry is generation,
// over the harness's own less each of package probe's own settings (its *Setting constants), so
// none reaches it from the harness: each setting that names a resource of the run
// (probeResourceSettings), then the probe build's own, its timing alone
// (runCheck.probeBuildSettings). The probe registers and sends through the first live listener
// replica that is not the edge's, at the run's start the first such listener's first generation,
// with the bearer the run's listeners admit, which a file under the work directory holds, written
// at the first generation's start, and dials the run's servers as its holder session's user, the
// generation's nats_user. An observation build (observationBuildTag), which serves its control and
// requires its address, gets 127.0.0.1:0: it binds a free loopback port and names it in its output
// (probeControlAddress), so no other process can take the port between its choice and its bind;
// every other build refuses that setting at its start, so it gets none.
func (w *loadWorkload) probeEnv(g *ProbeGeneration, generation RunGeneration) ([]string, map[string]string, error) {
	listeners := w.liveReplicas()
	if len(listeners) == 0 {
		return nil, nil, fmt.Errorf("load workload: probe generation %s has no live listener to register and send through", generation.InstanceID)
	}
	if w.probeTokenFile == "" {
		token := filepath.Join(w.oc.WorkDir, "probe-bearer")
		if err := os.WriteFile(token, []byte(w.apiToken), 0o600); err != nil {
			return nil, nil, err
		}
		w.probeTokenFile = token
	}
	values := map[string]string{
		probe.ListenerURLSetting: "http://" + listeners[0].Address,
		probe.NATSURLsSetting:    w.natsURLs(generation.NATSUser),
		probe.MetricsAddrSetting: generation.Address,
		probe.TokenFileSetting:   w.probeTokenFile,
		probe.SessionSetting:     g.SessionID,
		probe.SenderSetting:      g.SenderID,
		probe.RoleSetting:        g.Role,
		"HOME":                   w.home(generation),
	}
	for _, build := range w.oc.Run.Builds {
		if build.Program != programProbe {
			continue
		}
		if slices.Contains(build.Tags, observationBuildTag) {
			values[probe.ControlAddrSetting] = "127.0.0.1:0"
		}
		maps.Copy(values, build.Settings)
	}
	base := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(probeResourceSettings, key) || slices.Contains(probeTimingSettings, key)
	})
	return base, values, nil
}

// probeControlAddress is the address the control server of child, the observation build of probe
// generation instanceID, bound: the addr of its listening line for the server control
// (cmd/envoy-probe/README.md, "Standard output"), a loopback address with a port. The probe writes
// that line before it serves /metrics, so the line is in its output pipe once the generation is
// ready; the spool reads that pipe on a goroutine of its own, so the read polls the spool's output
// within the ready timeout. It refuses, naming the generation, where the process ends or the
// timeout passes with no such line, and where the line names another address.
func (w *loadWorkload) probeControlAddress(ctx context.Context, instanceID string, child *ProcessSpool) (string, error) {
	refused := func(why error) error {
		return fmt.Errorf("load workload: probe generation %s is ready, but its output names no address of its control server: %w", instanceID, why)
	}
	reader, ok := w.oc.Recorder.Store.(ObjectReader)
	if !ok {
		return "", refused(errors.New("the attempt's store reads nothing back"))
	}
	readCtx, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	for {
		var ended bool
		select {
		case <-child.Done():
			ended = true
		default:
		}
		data, err := child.Snapshot(readCtx, reader)
		for line := range bytes.Lines(data) {
			var listening struct {
				Event  string `json:"event"`
				Server string `json:"server"`
				Addr   string `json:"addr"`
			}
			if json.Unmarshal(line, &listening) != nil || listening.Event != "listening" || listening.Server != "control" {
				continue
			}
			if !loopbackAddress(listening.Addr) {
				return "", refused(fmt.Errorf("its listening line names %q, no loopback address with a port", listening.Addr))
			}
			return listening.Addr, nil
		}
		switch {
		case err != nil:
			return "", refused(err)
		case ended:
			return "", refused(errors.New("its process ended with no listening line for its control server"))
		}
		if err := workloadSleep(readCtx, 20*time.Millisecond); err != nil {
			return "", refused(fmt.Errorf("no listening line for its control server within the ready timeout: %w", err))
		}
	}
}

func (w *loadWorkload) startPostgres(ctx context.Context) error {
	dsn, err := startRecordedPostgres(ctx, w.oc.Recorder, w.oc.WorkDir, w.opts.Command, w.opts.ReadyTimeout)
	if err == nil {
		w.dsn = dsn
	}
	return err
}

func (w *loadWorkload) node(ctx context.Context, name, command string) (nodeAnswer, error) {
	index := slices.IndexFunc(w.opts.Servers, func(server WorkloadServer) bool { return server.Name == name })
	if index < 0 {
		return nodeAnswer{}, fmt.Errorf("load cluster: no server %s", name)
	}
	return w.request(ctx, w.opts.Servers[index].ControlDir, command)
}

// request writes command as a request to the supervisor of the control directory dir, envoy-node
// or envoy-replica, and answers its answer once it is whole; an answer's error is the request's.
func (w *loadWorkload) request(ctx context.Context, dir, command string) (nodeAnswer, error) {
	return w.requestBody(ctx, dir, command, nil)
}

// requestBody is request with body, which the request file holds after its command's line.
func (w *loadWorkload) requestBody(ctx context.Context, dir, command string, body []byte) (nodeAnswer, error) {
	return askControl(ctx, dir, fmt.Sprintf("driver-%08d", w.nodeID.Add(1)), command, body)
}

type workloadNodes struct{ work *loadWorkload }

// KillServer opens the consumer sampler's kill window before it asks the node for the kill, so
// that no consumer read the kill cuts short can end its sample before the sampler turns to the
// servers the kill leaves running.
func (n workloadNodes) KillServer(ctx context.Context, name string) error {
	w := n.work
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	w.openKillWindow(name)
	if _, err := w.node(ctx, name, "kill"); err != nil {
		return err
	}
	w.serverSample(name).restartExpected = true
	return nil
}

// RestartServer records the restart in the consumer sampler's kill window once the node has
// completed it (restartedInKillWindow).
func (n workloadNodes) RestartServer(ctx context.Context, name string) error {
	w := n.work
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	if !w.serverSample(name).restartExpected {
		return fmt.Errorf("load cluster: %s has no planned kill to restart", name)
	}
	if _, err := w.node(ctx, name, "restart"); err != nil {
		return err
	}
	w.restartedInKillWindow(name)
	return nil
}

// WaitStreamAccepts publishes a recovery probe until JetStream acknowledges one. Each probe is a
// publish of its own, so each is recorded with its own outcome, the refused ones too.
func (n workloadNodes) WaitStreamAccepts(ctx context.Context) error {
	for {
		err := n.work.publishStored(ctx, "notifications.load.recovery", workloadRaw(map[string]any{"kind": "recovery_probe"}))
		if err == nil {
			return nil
		}
		if err := workloadSleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// stepRead reads path of server: through ReadStep where it is set, else with client from the route
// of the server's monitor, or of its profiler for /debug/pprof/.
func (w *loadWorkload) stepRead(ctx context.Context, client *http.Client, server StepServer, path string) ([]byte, error) {
	if w.opts.ReadStep != nil {
		return w.opts.ReadStep(ctx, server, path)
	}
	index := slices.IndexFunc(w.opts.Servers, func(node WorkloadServer) bool { return node.Name == server.Name })
	if index < 0 {
		return nil, fmt.Errorf("load cluster: no server %s", server.Name)
	}
	node := w.opts.Servers[index]
	port := node.MonitorPort
	if strings.HasPrefix(path, "/debug/pprof/") {
		port = node.ProfPort
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+node.hostPort(port)+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err == nil && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("node %s %s: HTTP %d", server.Name, path, response.StatusCode)
	}
	return raw, err
}

// stepReads is a step's reader of each server's paths. memory.current and memory.stat are both in
// one read-cgroup answer of the server's envoy-node, which answers at its next poll: it asks each
// node once a step and serves both paths from that answer, so the pair costs the step's 5-second
// window one node round trip, not two. Every other path, and every path where ReadStep is set, is
// stepRead's.
func (w *loadWorkload) stepReads() func(context.Context, StepServer, string) ([]byte, error) {
	var mu sync.Mutex
	cgroups := map[string]func() (nodeAnswer, error){}
	return func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		if w.opts.ReadStep != nil || (path != "memory.current" && path != "memory.stat") {
			return w.stepRead(ctx, w.opts.HTTP, server, path)
		}
		mu.Lock()
		read := cgroups[server.Name]
		if read == nil {
			read = sync.OnceValues(func() (nodeAnswer, error) { return w.node(ctx, server.Name, "read-cgroup") })
			cgroups[server.Name] = read
		}
		mu.Unlock()
		answer, err := read()
		if err != nil {
			return nil, err
		}
		if answer.Cgroup == nil {
			return nil, errors.New("load cluster: node returned no cgroup read")
		}
		if path == "memory.current" {
			return []byte(strconv.FormatUint(answer.Cgroup.MemoryCurrent, 10) + "\n"), nil
		}
		var text strings.Builder
		for key, value := range answer.Cgroup.MemoryStat {
			fmt.Fprintf(&text, "%s %d\n", key, value)
		}
		return []byte(text.String()), nil
	}
}

func (w *loadWorkload) collectStep(ctx context.Context, phase string, index int, factor float64) error {
	collector := StepCollector{Client: w.opts.HTTP, Read: w.stepReads(), StoreRead: w.storeRead,
		PublishAckSamples: w.publishAcks, FetchSamples: w.fetchTimes,
		CheckNoAuditSubscribers: w.oc.Run.Run.Audit == nil, IncludingAuditAdvisories: w.oc.Run.Run.Audit != nil}
	for _, server := range w.opts.Servers {
		collector.Servers = append(collector.Servers, StepServer{Name: server.Name, Accounts: w.auth.Accounts()})
	}
	step, err := collector.Collect(ctx, phase, index, factor)
	w.steps = append(w.steps, step)
	return errors.Join(err, w.emit(ctx, "step", step))
}

// sampleProcesses observes the memory and CPU of each program generation, the harness, each server
// and each fan-out replica's container, and writes them as a process_sample line. The step's
// sampler and the replica controller's signals both call it, so it holds sampleMu.
func (w *loadWorkload) sampleProcesses(ctx context.Context) error {
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	if w.hz == 0 {
		raw, err := exec.CommandContext(ctx, "getconf", "CLK_TCK").Output()
		if err != nil {
			return err
		}
		w.hz, err = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || w.hz == 0 {
			return errors.New("load workload: getconf returned no clock tick rate")
		}
	}
	for id, child := range w.children {
		resource := w.resources[id]
		if resource == nil {
			continue
		}
		if err := w.sampleChildProcess(child, resource, os.ReadFile, os.Stat); err != nil {
			return err
		}
	}
	if w.resources["harness"] == nil {
		w.resources["harness"] = &R3Process{Name: "harness", Kind: "harness", MemorySource: "rss"}
	}
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	status, err := ParseProcStatus(raw)
	if err != nil {
		return err
	}
	raw, err = os.ReadFile("/proc/self/stat")
	if err != nil {
		return err
	}
	stat, err := ParseProcStat(raw)
	if err != nil {
		return err
	}
	if err := w.resources["harness"].Observe(time.Now().UTC(), status.VmRSSKB*1024, w.cpuTime(stat)); err != nil {
		return err
	}
	// Each server's node, each replica's supervisor and the route-proxies container's supervisor
	// answers at its next poll, so every one is asked at once; the answers apply in server order,
	// then replica order, then the route proxies', and the first error in that order is the sample's.
	type serverRead struct {
		varz   []byte
		answer nodeAnswer
		err    error
		lost   bool
	}
	reads := make([]serverRead, len(w.opts.Servers))
	replicas := w.startedReplicas()
	replicaReads := make([]serverRead, len(replicas))
	lostAfter := cmp.Or(w.opts.NodeLostAfter, defaultNodeLostAfter)
	var asked sync.WaitGroup
	for i, server := range w.opts.Servers {
		asked.Go(func() {
			if w.opts.StartCluster != nil {
				reads[i].varz, reads[i].err = w.stepRead(ctx, w.opts.HTTP, StepServer{Name: server.Name}, "/varz")
				return
			}
			readCtx, cancel := context.WithTimeoutCause(ctx, lostAfter, errNodeSilent)
			defer cancel()
			reads[i].answer, reads[i].err = w.node(readCtx, server.Name, "read-cgroup")
			reads[i].lost = reads[i].err != nil && ctx.Err() == nil && errors.Is(context.Cause(readCtx), errNodeSilent)
		})
	}
	for i, id := range replicas {
		asked.Go(func() {
			readCtx, cancel := context.WithTimeoutCause(ctx, lostAfter, errNodeSilent)
			defer cancel()
			replicaReads[i].answer, replicaReads[i].err = w.replicaRequest(readCtx, id, "read-cgroup")
			replicaReads[i].lost = replicaReads[i].err != nil && ctx.Err() == nil && errors.Is(context.Cause(readCtx), errNodeSilent)
		})
	}
	var proxiesRead serverRead
	routeProxies := ""
	if w.native != nil {
		routeProxies = w.native.routeProxies
	}
	if routeProxies != "" {
		asked.Go(func() {
			readCtx, cancel := context.WithTimeoutCause(ctx, lostAfter, errNodeSilent)
			defer cancel()
			proxiesRead.answer, proxiesRead.err = w.request(readCtx, routeProxies, "read-cgroup")
			proxiesRead.lost = proxiesRead.err != nil && ctx.Err() == nil && errors.Is(context.Cause(readCtx), errNodeSilent)
		})
	}
	asked.Wait()
	for i, server := range w.opts.Servers {
		if w.resources[server.Name] == nil {
			w.resources[server.Name] = &R3Process{Name: server.Name, Kind: "nats_server", MemorySource: "cgroup"}
		}
		read := reads[i]
		if w.opts.StartCluster == nil {
			if err := w.recordContainer(server.Name, read.answer, read.lost); err != nil {
				return err
			}
		}
		if read.err != nil {
			return read.err
		}
		if w.opts.StartCluster != nil {
			// An in-process server has no separate container. Its own monitor
			// reports real process RSS and instantaneous CPU, not a fake cgroup.
			varz, err := ParseVarz(read.varz)
			if err != nil {
				return err
			}
			resource := w.resources[server.Name]
			resource.MemorySource = "rss"
			memory, cpu := uint64(max(0, varz.Mem)), varz.CPU/100
			if resource.PeakMemoryBytes == nil || memory > *resource.PeakMemoryBytes {
				resource.PeakMemoryBytes = &memory
			}
			if resource.PeakCPUCores == nil || cpu > *resource.PeakCPUCores {
				resource.PeakCPUCores = &cpu
			}
			resource.EndMemoryBytes, resource.EndCPUCores = &memory, &cpu
		} else {
			if err := w.observeServerSample(server.Name, read.answer); err != nil {
				return err
			}
		}
	}
	for i, id := range replicas {
		if w.resources[id] == nil {
			w.resources[id] = &R3Process{Name: id, Kind: "program", InstanceID: &id, MemorySource: "cgroup"}
		}
		read := replicaReads[i]
		if err := w.recordReplicaContainer(id, read.answer, read.lost); err != nil {
			return err
		}
		if read.err != nil {
			return fmt.Errorf("load workload: %s: %w", id, read.err)
		}
		if err := w.observeReplicaSample(id, read.answer); err != nil {
			return err
		}
	}
	if routeProxies != "" {
		if w.resources[routeProxiesContainer] == nil {
			w.resources[routeProxiesContainer] = &R3Process{Name: routeProxiesContainer, Kind: "route_proxies", MemorySource: "cgroup"}
		}
		if err := w.recordProxyContainer(proxiesRead.answer, proxiesRead.lost); err != nil {
			return err
		}
		if proxiesRead.err != nil {
			return fmt.Errorf("load cluster: %s: %w", routeProxiesContainer, proxiesRead.err)
		}
		if err := w.observeProxySample(proxiesRead.answer); err != nil {
			return err
		}
	}
	return w.emit(ctx, "process_sample", w.processSnapshot())
}

// recordContainer keeps server name's container (R3Process.Container) from its node's read-cgroup
// answer, or, where lost says its node answered none within NodeLostAfter, keeps the last answer's
// with the time it was lost. An OOM kill that the answer's memory.events counts, and a lost node,
// each fail the sample as a dead server does, naming the container's state.
func (w *loadWorkload) recordContainer(name string, answer nodeAnswer, lost bool) error {
	resource := w.resources[name]
	if lost {
		var container NATSContainer
		if resource.Container != nil {
			container = *resource.Container
		}
		container.LostAt = new(time.Now().UTC())
		resource.Container = &container
		return w.containerLost("load cluster: "+name, container.ReadAt, container.state)
	}
	if answer.At.IsZero() {
		return nil
	}
	container := &NATSContainer{ReadAt: new(answer.At)}
	if resource.Container != nil {
		container.Windows = resource.Container.Windows
	}
	if answer.Cgroup != nil {
		container.MemoryCurrent = new(answer.Cgroup.MemoryCurrent)
		container.MemoryMax, container.MemoryEvents, container.CPUMax = answer.Cgroup.MemoryMax, answer.Cgroup.MemoryEvents, answer.Cgroup.CPUMax
		container.CPUUsageUsec = answer.Cgroup.CPUUsageUsec
		if usage := answer.Cgroup.CPUUsageUsec; usage != nil {
			if w.natsSamples == nil {
				w.natsSamples = map[string][]replicaSample{}
			}
			w.natsSamples[name] = append(w.natsSamples[name], replicaSample{at: answer.At, memory: answer.Cgroup.MemoryCurrent, usage: *usage})
		}
	}
	if answer.Proc != nil {
		container.GoMemLimit = answer.Proc.GoMemLimit
	}
	resource.Container = container
	return containerOOMKilled("load cluster: "+name, "server", container.MemoryEvents, container.state, answer)
}

// recordReplicaContainer keeps replica id's container (R3Process.ReplicaContainer) from its
// supervisor's read-cgroup answer, with the windows the container's record holds so far, as
// recordContainer keeps a server's: a lost supervisor, and an OOM kill that memory.events counts,
// each fail the sample, naming the container's state.
func (w *loadWorkload) recordReplicaContainer(id string, answer nodeAnswer, lost bool) error {
	resource := w.resources[id]
	previous := resource.ReplicaContainer
	if lost {
		var container ReplicaContainer
		if previous != nil {
			container = *previous
		}
		container.LostAt = new(time.Now().UTC())
		resource.ReplicaContainer = &container
		return w.containerLost("load workload: "+id, container.ReadAt, container.state)
	}
	if answer.At.IsZero() {
		return nil
	}
	container := &ReplicaContainer{ReadAt: new(answer.At), Windows: []ReplicaWindow{}}
	if previous != nil {
		container.Windows = previous.Windows
	}
	if answer.Cgroup != nil {
		container.MemoryCurrent = new(answer.Cgroup.MemoryCurrent)
		container.MemoryMax, container.MemoryEvents, container.CPUMax = answer.Cgroup.MemoryMax, answer.Cgroup.MemoryEvents, answer.Cgroup.CPUMax
	}
	resource.ReplicaContainer = container
	return containerOOMKilled("load workload: "+id, "program", container.MemoryEvents, container.state, answer)
}

// containerLost is the failure of the container what names, whose supervisor answered no
// read-cgroup within NodeLostAfter, naming its last read where readAt says it answered one.
func (w *loadWorkload) containerLost(what string, readAt *time.Time, state func() string) error {
	err := fmt.Errorf("%s is lost: its node answered no read-cgroup within %s", what, cmp.Or(w.opts.NodeLostAfter, defaultNodeLostAfter))
	if readAt == nil {
		return fmt.Errorf("%w, and never answered one", err)
	}
	return fmt.Errorf("%w; its container's last %s", err, state())
}

// containerOOMKilled is the failure of the container what names, whose memory.events counts an
// OOM kill, as a dead process's is, naming its state and whether its process, as process names it,
// still ran; nil where events counts none.
func containerOOMKilled(what, process string, events map[string]uint64, state func() string, answer nodeAnswer) error {
	if events["oom_kill"] == 0 {
		return nil
	}
	err := fmt.Errorf("%s was OOM-killed: its container's %s; %s running %t, PID %d", what, state(), process, answer.Running, answer.PID)
	if answer.Error != "" {
		err = fmt.Errorf("%w; its node: %s", err, answer.Error)
	}
	return err
}

// observeReplicaSample keeps replica id's resources from its supervisor's read-cgroup answer: the
// memory and CPU of its container's cgroup, since the container holds the program and its
// supervisor alone, and its limits are the container's. Each read joins the replica's samples
// (recordContainerWindows).
func (w *loadWorkload) observeReplicaSample(id string, answer nodeAnswer) error {
	if answer.Cgroup == nil || answer.Cgroup.CPUUsageUsec == nil {
		return fmt.Errorf("load workload: %s's container read gave no memory.current and cpu.stat usage_usec", id)
	}
	memory, usage := answer.Cgroup.MemoryCurrent, *answer.Cgroup.CPUUsageUsec
	if err := w.resources[id].Observe(answer.At, memory, time.Duration(usage)*time.Microsecond); err != nil {
		return fmt.Errorf("load workload: %s: %w", id, err)
	}
	if w.replicaSamples == nil {
		w.replicaSamples = map[string][]replicaSample{}
	}
	w.replicaSamples[id] = append(w.replicaSamples[id], replicaSample{at: answer.At, memory: memory, usage: usage})
	return nil
}

// recordProxyContainer keeps the route-proxies container (R3Process.ProxyContainer) from its
// supervisor's read-cgroup answer, with the windows its record holds so far, as
// recordReplicaContainer keeps a replica's: a lost supervisor, and an OOM kill that memory.events
// counts, each fail the sample, naming the container's state, since no route runs without its
// proxy.
func (w *loadWorkload) recordProxyContainer(answer nodeAnswer, lost bool) error {
	resource := w.resources[routeProxiesContainer]
	previous := resource.ProxyContainer
	what := "load cluster: " + routeProxiesContainer
	if lost {
		var container ProxyContainer
		if previous != nil {
			container = *previous
		}
		container.LostAt = new(time.Now().UTC())
		resource.ProxyContainer = &container
		return w.containerLost(what, container.ReadAt, container.state)
	}
	if answer.At.IsZero() {
		return nil
	}
	container := &ProxyContainer{ReadAt: new(answer.At), ProxySpinNS: answer.ProxySpinNS, OutsideServerLimits: true, Windows: []ProxyWindow{}}
	if previous != nil {
		container.Windows = previous.Windows
	}
	if answer.Cgroup != nil {
		container.MemoryCurrent = new(answer.Cgroup.MemoryCurrent)
		container.MemoryMax, container.MemoryEvents, container.CPUMax = answer.Cgroup.MemoryMax, answer.Cgroup.MemoryEvents, answer.Cgroup.CPUMax
		container.CPUUsageUsec = answer.Cgroup.CPUUsageUsec
	}
	resource.ProxyContainer = container
	if container.MemoryEvents["oom_kill"] > 0 {
		return fmt.Errorf("%s was OOM-killed: its container's %s", what, container.state())
	}
	return nil
}

// proxySample is one read of the route-proxies container: when, its memory.current, cpu.stat's
// usage_usec, and how long its proxies had spun.
type proxySample struct {
	replicaSample
	spin uint64
}

// observeProxySample keeps the route-proxies container's resources from its supervisor's
// read-cgroup answer, the memory and CPU of its cgroup, which holds the proxies and their
// supervisor alone, and adds the read to its samples (recordContainerWindows). A read with no
// proxy spin is one of a supervisor that runs no proxy, which fails the sample.
func (w *loadWorkload) observeProxySample(answer nodeAnswer) error {
	if answer.Cgroup == nil || answer.Cgroup.CPUUsageUsec == nil {
		return fmt.Errorf("load cluster: %s's container read gave no memory.current and cpu.stat usage_usec", routeProxiesContainer)
	}
	if answer.ProxySpinNS == nil {
		return fmt.Errorf("load cluster: %s's read gave no proxy_spin_ns: its supervisor runs no route proxy", routeProxiesContainer)
	}
	memory, usage := answer.Cgroup.MemoryCurrent, *answer.Cgroup.CPUUsageUsec
	if err := w.resources[routeProxiesContainer].Observe(answer.At, memory, time.Duration(usage)*time.Microsecond); err != nil {
		return fmt.Errorf("load cluster: %s: %w", routeProxiesContainer, err)
	}
	w.proxySamples = append(w.proxySamples, proxySample{replicaSample{at: answer.At, memory: memory, usage: usage}, *answer.ProxySpinNS})
	return nil
}

// serverProcessSample stitches sampled CPU across a harness-planted restart. The resource's
// last real CPU sample stays unchanged while only the container's memory is readable.
type serverProcessSample struct {
	pid             int
	start           uint64
	ticks           uint64
	retired         uint64
	lastAt          time.Time
	restartExpected bool
}

// serverSample is called with sampleMu held.
func (w *loadWorkload) serverSample(name string) *serverProcessSample {
	if w.serverSamples == nil {
		w.serverSamples = make(map[string]*serverProcessSample)
	}
	if w.serverSamples[name] == nil {
		w.serverSamples[name] = &serverProcessSample{}
	}
	return w.serverSamples[name]
}

func (w *loadWorkload) observeServerSample(name string, answer nodeAnswer) error {
	sample := w.serverSample(name)
	if answer.Error != "" {
		return errors.New(answer.Error)
	}
	if answer.Cgroup == nil || answer.At.IsZero() || (!sample.lastAt.IsZero() && !answer.At.After(sample.lastAt)) {
		return fmt.Errorf("load cluster: %s needs a cgroup read with increasing sample time", name)
	}
	resource := w.resources[name]
	if answer.PlannedDown {
		if !sample.restartExpected || answer.Running || answer.PID != 0 || answer.Proc != nil {
			return fmt.Errorf("load cluster: %s returned an unplanned or inconsistent outage", name)
		}
		memory := answer.Cgroup.MemoryCurrent
		if resource.PeakMemoryBytes == nil || memory > *resource.PeakMemoryBytes {
			resource.PeakMemoryBytes = new(memory)
		}
		resource.EndMemoryBytes = new(memory)
		sample.lastAt = answer.At
		return nil
	}
	if !answer.Running || answer.PID <= 0 || answer.Proc == nil {
		return fmt.Errorf("load cluster: %s unexpectedly has no running process sample", name)
	}
	stat := answer.Proc.Stat
	if stat.Pid != answer.PID || answer.Proc.Status.Pid != answer.PID {
		return fmt.Errorf("load cluster: %s proc identities do not name PID %d", name, answer.PID)
	}
	ticks, retired := stat.UTime+stat.STime, sample.retired
	same := sample.pid == answer.PID && sample.start == stat.StartTime
	if sample.pid != 0 {
		switch {
		case same && sample.restartExpected:
			return fmt.Errorf("load cluster: %s returned the retired process generation", name)
		case same && ticks < sample.ticks:
			return fmt.Errorf("load cluster: %s live generation CPU ticks decreased", name)
		case !same && !sample.restartExpected:
			return fmt.Errorf("load cluster: %s changed process generation without a planned restart", name)
		case !same:
			retired += sample.ticks
		}
	}
	if err := resource.Observe(answer.At, answer.Cgroup.MemoryCurrent, w.cpuTime(ProcStat{UTime: retired + ticks})); err != nil {
		return err
	}
	sample.pid, sample.start, sample.ticks, sample.retired = answer.PID, stat.StartTime, ticks, retired
	sample.lastAt, sample.restartExpected = answer.At, false
	return nil
}

// sampleChildProcess keeps the last real sample when the child ends during its /proc reads.
// Done also prevents a later process with the same PID from being charged to this generation.
// A missing proc directory can precede Done, which closes only after Wait records its result.
func (w *loadWorkload) sampleChildProcess(child *ProcessSpool, resource *R3Process, readFile func(string) ([]byte, error), statFile func(string) (os.FileInfo, error)) error {
	done := child.Done()
	select {
	case <-done:
		return nil
	default:
	}
	pid := child.PID()
	dir := fmt.Sprintf("/proc/%d", pid)
	raw, err := readFile(dir + "/status")
	var status ProcStatus
	var stat ProcStat
	if err == nil {
		status, err = ParseProcStatus(raw)
	}
	if err == nil {
		raw, err = readFile(dir + "/stat")
	}
	if err == nil {
		stat, err = ParseProcStat(raw)
	}
	select {
	case <-done:
		return nil
	default:
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil && (status.Pid != pid || stat.Pid != pid) {
		err = fmt.Errorf("load workload: child %d proc sample names status PID %d and stat PID %d", pid, status.Pid, stat.Pid)
	}
	if err != nil {
		if _, statErr := statFile(dir); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		select {
		case <-done:
			return nil
		default:
		}
		return err
	}
	return resource.Observe(time.Now().UTC(), status.VmRSSKB*1024, w.cpuTime(stat))
}

// cpuTime is the CPU time, user and system, of the process stat reads, whose clock ticks w.hz
// times a second.
func (w *loadWorkload) cpuTime(stat ProcStat) time.Duration {
	return time.Duration(stat.UTime+stat.STime) * time.Second / time.Duration(w.hz)
}

// processSnapshot is a copy of each process's resource record, by name.
func (w *loadWorkload) processSnapshot() []R3Process {
	processes := make([]R3Process, 0, len(w.resources))
	for _, resource := range w.resources {
		processes = append(processes, *resource)
	}
	slices.SortFunc(processes, func(a, b R3Process) int { return strings.Compare(a.Name, b.Name) })
	return processes
}

// consumerSampleRecord is one consumer sample. Source is api for a read of the JetStream API and
// jsz for a read of the survivors' /jsz in a kill window; a sample holds the rows of its source
// alone, so a jsz sample has no requests, pages or direct reads, and an api sample no jsz reads.
type consumerSampleRecord struct {
	ConsumerReadRecord
	Source       string                     `json:"source"`
	Pages        []consumerPageRecord       `json:"pages"`
	DirectReads  []consumerDirectReadRecord `json:"direct_reads"`
	JszReads     []consumerJszRead          `json:"jsz_reads,omitempty"`
	RestartReads []consumerRestartRead      `json:"restart_reads,omitempty"`
	KillWindow   *consumerKillWindow        `json:"kill_window,omitempty"`
}

// consumerKillWindow is the window of a planted server kill: from when the harness asked the
// node for the kill until the first sample whose /jsz answers name, for every consumer, one
// leader on a live server. EndedAt is when that sample's last answer came, null while the window
// is open. Killed is each server the window's kills took down, and Restarted each of them whose
// restart by the harness has completed.
type consumerKillWindow struct {
	Killed    []string        `json:"killed"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at"`
	Restarted []killedRestart `json:"restarted,omitempty"`
}

// killedRestart is a killed server whose restart by the harness completed at RestartedAt, and when
// it first answered a read of its own since then, null until it has. A follower's cluster.leader
// can still name the killed server during an election, so a leader on it is live only once both
// have happened.
type killedRestart struct {
	Server      string     `json:"server"`
	RestartedAt time.Time  `json:"restarted_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
}

// consumerRestartRead is a kill window sample's /varz read of a restarted server that had not
// answered one since its restart, timed as a step read, its answer stored after the timed sample.
type consumerRestartRead struct {
	Server string    `json:"server"`
	Read   TimedRead `json:"read"`
}

// consumerJszRead is a kill window sample's /jsz read of one server the kill left running: each
// page it began, timed as the step collector times one, with its reply stored after the timed
// sample, and Error where the read did not answer or could not begin.
type consumerJszRead struct {
	Server string      `json:"server"`
	Pages  []TimedRead `json:"pages"`
	Error  *string     `json:"error"`
}

type consumerPageRecord struct {
	Request       string            `json:"request"`
	Total         int               `json:"total"`
	Offset        int               `json:"offset"`
	Limit         int               `json:"limit"`
	ConsumerInfos int               `json:"consumer_infos"`
	Missing       []string          `json:"missing"`
	Offline       map[string]string `json:"offline"`
	Raw           *ObjectRef        `json:"raw"`
	Error         string            `json:"error,omitempty"`
}

// consumerDirectReadRecord is the CONSUMER.INFO of one name a page answered in missing, with the
// server's answer stored as it came. Gone is true where that answer is consumer not found (10014).
type consumerDirectReadRecord struct {
	Request string     `json:"request"`
	Name    string     `json:"name"`
	Gone    bool       `json:"gone"`
	Raw     *ObjectRef `json:"raw"`
	Error   string     `json:"error,omitempty"`
}

// sampleConsumers reads every consumer of the stream and records the read, a failed one as
// missed. previous is the start of the read before it on the sampler's cadence (runStep), zero
// for a read off that cadence: the time between the two starts can raise consumer_reads'
// max_gap_s. It answers the start of its own read.
//
// The read is the stream's STREAM.INFO, every page of its CONSUMER.LIST and a CONSUMER.INFO of each
// name a page answers in missing (readConsumers), inside the whole sample's bus.RequestTimeout
// bound. A STREAM.INFO or CONSUMER.INFO with no answer is sent again each second, and a page with
// no answer once more after the server's gather; the first answer of each request is the one the
// sample uses, and each send's answer is stored. Only infos of used pages and direct reads enter
// values.
// A server error or a sample not complete within the bound is missed and fails the step.
// authReloadMu is held from before the read's start until its requests' contexts have ended.
//
// From a planted server kill until the kill window it opens ends, the read is instead the /jsz of
// each server the kill left running (readKillWindow), which takes no authReloadMu. The sample in
// flight when a window opens gives up its API read, keeps none of its rows, and reads /jsz within
// what is left of its own bound. The first complete sample whose answers name one live leader for
// every consumer ends the window, and its record keeps when.
func (w *loadWorkload) sampleConsumers(ctx context.Context, previous time.Time) (time.Time, error) {
	window, opens := w.currentKillWindow()
	if window == nil {
		w.authReloadMu.Lock()
	}
	start := time.Now()
	readCtx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	var read consumerRead
	var survivors killWindowRead
	var err error
	if window == nil {
		apiCtx, stopAPI := context.WithCancel(readCtx)
		go func() {
			select {
			case <-opens:
				stopAPI()
			case <-apiCtx.Done():
			}
		}()
		read, err = w.readConsumers(apiCtx)
		stopAPI()
		w.authReloadMu.Unlock()
		select {
		case <-opens:
			window, _ = w.currentKillWindow()
		default:
		}
	}
	if window != nil {
		read = consumerRead{}
		survivors, err = w.readKillWindow(ctx, readCtx, window)
	}
	ended := time.Now()
	duration := ended.Sub(start)
	if err == nil {
		err = readCtx.Err()
		// A ready answer can win a deadline's select; it must not turn a late sample into a hit.
		if deadline, _ := readCtx.Deadline(); err == nil && (!ended.Before(deadline) || duration >= bus.RequestTimeout) {
			err = context.DeadlineExceeded
		}
	}
	durationMS := float64(duration) / float64(time.Millisecond)
	cancel()
	at := ended.UTC()
	record := consumerSampleRecord{ConsumerReadRecord: ConsumerReadRecord{At: at, Values: read.values, StartedAt: start.UTC(),
		DurationMS: &durationMS, Requests: read.requests}, Source: "api", Pages: make([]consumerPageRecord, 0, len(read.pages)),
		DirectReads: make([]consumerDirectReadRecord, 0, len(read.directReads))}
	var storageErr error
	store := func(server, request, path string, raw []byte) (*ObjectRef, string) {
		ref, err := w.storeRead(ctx, server, path, raw)
		if err != nil {
			storageErr = errors.Join(storageErr, fmt.Errorf("store %s reply: %w", request, err))
			return nil, err.Error()
		}
		return &ref, ""
	}
	for i := range read.requests {
		request := &read.requests[i]
		for j := range request.SendRecords {
			if send := &request.SendRecords[j]; send.reply != nil {
				send.Raw, send.Error = store("cluster", request.Name, request.object, send.reply)
			}
		}
	}
	used := func(slot int) (*ObjectRef, string) {
		send := read.requests[slot].SendRecords[read.requests[slot].used]
		return send.Raw, send.Error
	}
	for _, page := range read.pages {
		evidence := consumerPageRecord{Request: page.request, Total: page.Total, Offset: page.Offset, Limit: page.Limit,
			ConsumerInfos: len(page.Consumers), Missing: page.Missing, Offline: page.Offline}
		evidence.Raw, evidence.Error = used(page.slot)
		record.Pages = append(record.Pages, evidence)
	}
	for _, info := range read.directReads {
		evidence := consumerDirectReadRecord{Request: info.request, Name: info.name, Gone: info.gone}
		evidence.Raw, evidence.Error = used(info.slot)
		record.DirectReads = append(record.DirectReads, evidence)
	}
	if window != nil {
		if err == nil && survivors.led {
			w.closeKillWindow()
			window.EndedAt = &survivors.answered
		}
		record.Source, record.KillWindow, record.Values = "jsz", window, survivors.values()
		for _, answer := range survivors.answers {
			evidence := consumerJszRead{Server: answer.server, Pages: make([]TimedRead, 0, len(answer.pages))}
			if answer.err != nil {
				text := answer.err.Error()
				evidence.Error = &text
			}
			for _, page := range answer.pages {
				if page.raw != nil {
					var failure string
					if page.read.Object, failure = store(answer.server, answer.server+" "+page.read.Path, page.read.Path, page.raw); failure != "" {
						page.read.Error = &failure
					}
				}
				evidence.Pages = append(evidence.Pages, page.read)
			}
			record.JszReads = append(record.JszReads, evidence)
		}
		for _, restart := range survivors.restarts {
			if restart.raw != nil {
				var failure string
				if restart.read.Object, failure = store(restart.server, restart.server+" /varz", "/varz", restart.raw); failure != "" {
					restart.read.Error = &failure
				}
			}
			record.RestartReads = append(record.RestartReads, consumerRestartRead{Server: restart.server, Read: restart.read})
		}
	}
	if err != nil {
		record.Error = err.Error()
	}
	// The run's observers read the last consumer read (DriverView.Record and Settle) as its
	// consumers line holds it: one marshal of the record serves both.
	var value any = record
	var last json.RawMessage
	if w.driver().observed() {
		last = workloadRaw(record)
		value = last
	}
	// The gap from the read before is recorded with the counts, once the read ended, so that a wait
	// for recordMu (an observer's DriverView.Record) never lands in the read's duration.
	w.recordMu.Lock()
	if !previous.IsZero() {
		if gap := start.Sub(previous).Seconds(); w.consumerReads.MaxGapS == nil || gap > *w.consumerReads.MaxGapS {
			w.consumerReads.MaxGapS = &gap
		}
	}
	w.consumerReads.Reads++
	if err != nil {
		w.consumerReads.Missed++
	}
	if w.consumerReads.FirstAt == nil {
		w.consumerReads.FirstAt = &at
	}
	w.consumerReads.LastAt = &at
	if last != nil {
		w.lastConsumers = last
	}
	w.recordMu.Unlock()
	return start, errors.Join(err, storageErr, w.emit(ctx, "consumers", value))
}

// openKillWindow opens the consumer sampler's kill window for a kill of server, or adds server to
// the window already open; a server killed again has no completed restart.
func (w *loadWorkload) openKillWindow(server string) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil {
		w.killWindow = &consumerKillWindow{StartedAt: time.Now().UTC()}
	}
	w.killWindow.Killed = append(w.killWindow.Killed, server)
	w.killWindow.Restarted = slices.DeleteFunc(w.killWindow.Restarted, func(r killedRestart) bool { return r.Server == server })
	if w.windowOpens != nil {
		close(w.windowOpens)
	}
	w.windowOpens = make(chan struct{})
}

// currentKillWindow is a copy of the open kill window, nil where none is open, and a channel that
// closes when the next window opens.
func (w *loadWorkload) currentKillWindow() (*consumerKillWindow, <-chan struct{}) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.windowOpens == nil {
		w.windowOpens = make(chan struct{})
	}
	if w.killWindow == nil {
		return nil, w.windowOpens
	}
	window := *w.killWindow
	window.Killed, window.Restarted = slices.Clone(window.Killed), slices.Clone(window.Restarted)
	return &window, w.windowOpens
}

func (w *loadWorkload) closeKillWindow() {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	w.killWindow = nil
}

// restartedInKillWindow records that the harness's restart of server, which the open window's kills
// took down, has completed.
func (w *loadWorkload) restartedInKillWindow(server string) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil || !slices.Contains(w.killWindow.Killed, server) {
		return
	}
	w.killWindow.Restarted = append(w.killWindow.Restarted, killedRestart{Server: server, RestartedAt: time.Now().UTC()})
}

// restartAnswered records that server, restarted in the open window, answered a read of its own at
// at, unless it already had.
func (w *loadWorkload) restartAnswered(server string, at time.Time) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil {
		return
	}
	for i := range w.killWindow.Restarted {
		if restart := &w.killWindow.Restarted[i]; restart.Server == server && restart.AnsweredAt == nil {
			restart.AnsweredAt = &at
		}
	}
}

// killWindowRead is what one sample in a kill window read: each answer, one for each server the
// kill left running, or for each of them still serving an earlier read; each /varz read of a
// restarted server; whether the answers name one leader on a live server for every consumer they
// name; and when the last /jsz answer came.
type killWindowRead struct {
	answers  []jszServerAnswer
	restarts []restartReply
	led      bool
	answered time.Time
}

// jszServerAnswer is what one server's /jsz read of a sample came to: each page it began, the
// pages CollectJszPages parsed and the error that ended the read, once ended is set.
type jszServerAnswer struct {
	server string
	pages  []jszPageReply
	parsed []JszPage
	err    error
	ended  bool
}

// jszPageReply is one /jsz page of a read, timed as the step collector times a page (its path in
// read.Path), with its raw reply where it answered.
type jszPageReply struct {
	read TimedRead
	raw  []byte
}

// jszServerRead is a read's answer, which its goroutine fills under mu while the sample waits.
type jszServerRead struct {
	mu     sync.Mutex
	answer jszServerAnswer
}

// restartReply is a sample's /varz read of a restarted server (server), with its raw answer where
// that server answered it.
type restartReply struct {
	server string
	read   TimedRead
	raw    []byte
}

// restartRead is a /varz read's reply, which its goroutine fills under mu while the sample waits.
type restartRead struct {
	mu    sync.Mutex
	reply restartReply
}

// readKillWindow reads within ctx's sample bound the /jsz of each server the window's kills left
// running, paged as the step collector pages it (CollectJszPages, jszPagePath). A server serves one
// of the sampler's reads at a time: a read lives until its server answers or caller ends, past the
// sample's bound, since nats-server goes on building an answer its client gave up on; while a read
// is unanswered, a sample fails at once and begins no read. A read that fails ends the sample at
// once, and a read unanswered at the bound fails it.
//
// The sample is complete once every read answered and the answers together name as many consumers
// of the stream as any answer counts in the stream's consumer_count. The answers name a live
// leader for every consumer where each answer that names a consumer names the same leader, and that
// leader is live: a server the kill left running, or a killed server whose restart by the harness
// has completed and which has answered a read of its own since then (window.Restarted). Beside the
// /jsz reads, the sample reads /varz of each restarted server that has not answered one, within
// its bound; an answer from that server (its server_name) before the /jsz reads ended makes it live
// from this sample on. That read's failure fails nothing, and no /jsz read is made of a killed
// server.
func (w *loadWorkload) readKillWindow(caller, ctx context.Context, window *consumerKillWindow) (killWindowRead, error) {
	var result killWindowRead
	var survivors []string
	for _, server := range w.opts.Servers {
		if !slices.Contains(window.Killed, server.Name) {
			survivors = append(survivors, server.Name)
		}
	}
	if len(survivors) == 0 {
		return result, errors.New("consumer sample: the kill left no server running")
	}
	w.killMu.Lock()
	var busy []error
	for _, name := range survivors {
		if began, ok := w.jszReading[name]; ok {
			err := fmt.Errorf("%s /jsz: the read begun at %s is still unanswered, so no second read begins beside it", name, began.UTC().Format(time.RFC3339Nano))
			result.answers = append(result.answers, jszServerAnswer{server: name, err: err, ended: true})
			busy = append(busy, err)
		}
	}
	if len(busy) > 0 {
		w.killMu.Unlock()
		return result, errors.Join(busy...)
	}
	if w.jszReading == nil {
		w.jszReading = map[string]time.Time{}
	}
	for _, name := range survivors {
		w.jszReading[name] = time.Now()
	}
	w.killMu.Unlock()
	restartCtx, stopRestarts := context.WithCancel(ctx)
	defer stopRestarts()
	var restarts []*restartRead
	for _, restart := range window.Restarted {
		if restart.AnsweredAt != nil {
			continue
		}
		r := &restartRead{reply: restartReply{server: restart.Server, read: TimedRead{StartedAt: time.Now().UTC(), Path: "/varz"}}}
		restarts = append(restarts, r)
		go func() {
			raw, err := w.stepRead(restartCtx, w.opts.HTTP, StepServer{Name: restart.Server}, "/varz")
			if err == nil {
				var varz VarzSnapshot
				if varz, err = ParseVarz(raw); err == nil && varz.ServerName != restart.Server {
					err = fmt.Errorf("/varz of %s was answered by %s", restart.Server, varz.ServerName)
				}
			}
			at := time.Now().UTC()
			r.mu.Lock()
			r.reply.read.finish(at, err)
			if err == nil {
				r.reply.raw = raw
			}
			r.mu.Unlock()
		}()
	}
	reads := make([]*jszServerRead, len(survivors))
	ended := make(chan int, len(survivors))
	for i, name := range survivors {
		r := &jszServerRead{answer: jszServerAnswer{server: name}}
		reads[i] = r
		go func() {
			parsed, err := CollectJszPages(caller, func(ctx context.Context, offset int) ([]byte, error) {
				path := jszPagePath(jszPageLimit, offset)
				r.mu.Lock()
				page := len(r.answer.pages)
				r.answer.pages = append(r.answer.pages, jszPageReply{read: TimedRead{StartedAt: time.Now().UTC(), Path: path}})
				r.mu.Unlock()
				raw, err := w.stepRead(ctx, w.jszHTTP, StepServer{Name: name}, path)
				at := time.Now().UTC()
				r.mu.Lock()
				reply := &r.answer.pages[page]
				reply.read.finish(at, err)
				if err == nil {
					reply.raw = raw
				}
				r.mu.Unlock()
				return raw, err
			})
			r.mu.Lock()
			r.answer.parsed, r.answer.err, r.answer.ended = parsed, err, true
			r.mu.Unlock()
			w.killMu.Lock()
			delete(w.jszReading, name)
			w.killMu.Unlock()
			ended <- i
		}()
	}
	var failed, bound error
	for waiting := len(reads); waiting > 0 && failed == nil && bound == nil; {
		select {
		case i := <-ended:
			waiting--
			reads[i].mu.Lock()
			if err := reads[i].answer.err; err != nil {
				failed = fmt.Errorf("%s /jsz: %w", survivors[i], err)
			}
			reads[i].mu.Unlock()
		case <-ctx.Done():
			bound = ctx.Err()
		}
	}
	result.answered = time.Now().UTC()
	if w.afterKillWindowCut != nil {
		w.afterKillWindowCut()
	}
	var unanswered []error
	for _, r := range reads {
		r.mu.Lock()
		answer := r.answer
		answer.pages = slices.Clone(answer.pages)
		r.mu.Unlock()
		if !answer.ended {
			answer.err = fmt.Errorf("no answer when the sample ended: %w", cmp.Or(bound, errOtherJszReadFailed))
			for i := range answer.pages {
				if answer.pages[i].read.FinishedAt.IsZero() {
					answer.pages[i].read.finish(result.answered, answer.err)
				}
			}
			unanswered = append(unanswered, fmt.Errorf("%s /jsz: %w", answer.server, answer.err))
		}
		result.answers = append(result.answers, answer)
	}
	live := slices.Clone(survivors)
	for _, restart := range window.Restarted {
		if restart.AnsweredAt != nil {
			live = append(live, restart.Server)
		}
	}
	for _, r := range restarts {
		r.mu.Lock()
		reply := r.reply
		r.mu.Unlock()
		switch {
		case reply.read.FinishedAt.IsZero():
			reply.read.finish(result.answered, errRestartReadUnanswered)
		case reply.read.CompletedAt != nil && !reply.read.CompletedAt.After(result.answered):
			at := *reply.read.CompletedAt
			w.restartAnswered(reply.server, at)
			for i := range window.Restarted {
				if window.Restarted[i].Server == reply.server {
					window.Restarted[i].AnsweredAt = &at
				}
			}
			live = append(live, reply.server)
		}
		result.restarts = append(result.restarts, reply)
	}
	switch {
	case failed != nil:
		return result, failed
	case bound != nil:
		return result, cmp.Or(errors.Join(unanswered...), bound)
	}
	held, counted := false, 0
	leaders := map[string]string{}
	for _, answer := range result.answers {
		for _, page := range answer.parsed {
			for _, account := range page.AccountDetails {
				for _, stream := range account.Streams {
					if stream.Name != bus.Stream {
						continue
					}
					held, counted = true, max(counted, stream.State.ConsumerCount)
					for _, consumer := range stream.Consumers {
						leader := ""
						if consumer.Cluster != nil {
							leader = consumer.Cluster.Leader
						}
						if named, ok := leaders[consumer.Name]; ok && named != leader {
							leader = ""
						}
						leaders[consumer.Name] = leader
					}
				}
			}
		}
	}
	if !held {
		return result, fmt.Errorf("consumer sample incomplete: no /jsz answer holds stream %s", bus.Stream)
	}
	if len(leaders) < counted {
		return result, fmt.Errorf("consumer sample incomplete: the /jsz answers together name %d consumers of stream %s, and an answer counts %d", len(leaders), bus.Stream, counted)
	}
	result.led = true
	for _, leader := range leaders {
		result.led = result.led && slices.Contains(live, leader)
	}
	return result, nil
}

// jszNull is the value a /jsz sample records for a consumer's num_pending, num_waiting and
// cluster.leader: a follower's are not the leader's, and no answer can tell a leader's own.
var jszNull = json.RawMessage("null")

// errRestartReadUnanswered ends a restarted server's /varz read that had not answered when the
// sample's /jsz reads ended.
var errRestartReadUnanswered = errors.New("no answer when the sample's /jsz reads ended")

// errOtherJszReadFailed ends the reads of a kill window sample that another read's failure ended.
var errOtherJszReadFailed = errors.New("another /jsz read of the sample failed")

// values is each consumer the answered pages name, once, in name order, as the first server read
// that names it answered it, with num_pending, num_waiting and cluster.leader null.
func (r killWindowRead) values() []any {
	type entry struct {
		name  string
		value json.RawMessage
	}
	var entries []entry
	seen := map[string]bool{}
	for _, answer := range r.answers {
		for _, page := range answer.pages {
			var reply struct {
				Accounts []struct {
					Streams []struct {
						Name      string            `json:"name"`
						Consumers []json.RawMessage `json:"consumer_detail"`
					} `json:"stream_detail"`
				} `json:"account_details"`
			}
			// A reply that does not decode is its read's error already, and names no consumer.
			if page.raw == nil || json.Unmarshal(page.raw, &reply) != nil {
				continue
			}
			for _, account := range reply.Accounts {
				for _, stream := range account.Streams {
					if stream.Name != bus.Stream {
						continue
					}
					for _, raw := range stream.Consumers {
						var fields map[string]json.RawMessage
						var name string
						if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["name"], &name) != nil || name == "" || seen[name] {
							continue
						}
						seen[name] = true
						fields["num_pending"], fields["num_waiting"] = jszNull, jszNull
						var cluster map[string]json.RawMessage
						if json.Unmarshal(fields["cluster"], &cluster) == nil && cluster != nil {
							cluster["leader"] = jszNull
							fields["cluster"] = workloadRaw(cluster)
						}
						entries = append(entries, entry{name, workloadRaw(fields)})
					}
				}
			}
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	values := make([]any, 0, len(entries))
	for _, e := range entries {
		values = append(values, e.value)
	}
	return values
}

// consumerAnswered reports whether err, what one send of a consumer read came to, is the server's
// answer: an ended context, a timeout or a lost or reconnecting connection is no answer.
func consumerAnswered(err error) bool {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout),
		errors.Is(err, bus.ErrRequestLostWithConnection), errors.Is(err, bus.ErrReconnecting),
		errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrDisconnected), errors.Is(err, nats.ErrConnectionReconnecting):
		return false
	}
	return true
}

// consumerListLimit is the most consumers one CONSUMER.LIST page lists, the server's
// JSApiListLimit: the pages of a sample start at its multiples.
const consumerListLimit = 256

func consumerListPages(total int) int {
	return (total + consumerListLimit - 1) / consumerListLimit
}

// consumerRead is what one sample read: the healthy consumer infos, each request with each of its
// sends, and each page and direct read whose first answer the sample used.
type consumerRead struct {
	values      []any
	requests    []ConsumerReadRequest
	pages       []*consumerListPage
	directReads []*consumerInfoReply
}

// consumerAnswer is the outcome of one send of a request: the server's answer, which came at at as
// reply, or the error that ended the send, with at zero where no answer came. slot is its request in
// consumerRead.requests, and send its place among the request's sends.
type consumerAnswer struct {
	slot   int
	send   int
	at     time.Time
	reply  []byte
	stream *streamInfoReply
	page   *consumerListPage
	info   *consumerInfoReply
	err    error
}

// streamInfoReply is a STREAM.INFO answer: the consumers its stream holds, or the server's refusal.
type streamInfoReply struct {
	State struct {
		Consumers int `json:"consumer_count"`
	} `json:"state"`
	Error *jetstream.APIError `json:"error"`
}

// consumerListGather is how long nats-server's clustered CONSUMER.LIST waits for the infos of the
// consumers a page lists before it answers with the rest in missing (jsClusteredConsumerListRequest).
const consumerListGather = 4 * time.Second

// consumerListResendAfter is when, after its first send, a page with no answer is sent once more: a
// second after that send's gather ended, so two gathers of one page never overlap.
const consumerListResendAfter = consumerListGather + time.Second

// consumerInfoResendEvery is how often a STREAM.INFO or CONSUMER.INFO with no answer is sent again.
// Neither starts a gather.
const consumerInfoResendEvery = time.Second

// readConsumers reads the stream's STREAM.INFO, requests together every page of its CONSUMER.LIST
// that the stream's consumer count needs, and reads each name a page answers in missing with
// CONSUMER.INFO, all under ctx's one sample bound. A clustered list answers once it has gathered
// each listed consumer's info, after at most four seconds, with each consumer that did not answer
// in missing, and a list sent again before that answer starts another gather. So a page with no
// answer is sent once more only after its gather ended (consumerListResendAfter), and the server
// gathers the pages of a sample at the same time. A STREAM.INFO or CONSUMER.INFO starts no gather,
// and one with no answer is sent again each second. Every send stays open until the read ends, and
// the first answer of any send of a request is the one the sample uses. While the last page is
// full, or its total reaches past the pages requested, the pages after it that the total needs, at
// least one, are requested together.
//
// The sample is complete once every request answered, each missing name with its info or consumer
// not found, and no page listed an offline consumer. A refused or undecodable first answer, a page
// below its total that holds no position, and a page due again before its gather ended, which is
// then not sent, each end the sample at once.
func (w *loadWorkload) readConsumers(ctx context.Context) (consumerRead, error) {
	read := consumerRead{values: []any{}}
	sendCtx, cancel := context.WithCancel(ctx)
	answers := make(chan consumerAnswer)
	resends := make(chan int)
	var sends sync.WaitGroup
	defer func() {
		cancel()
		sends.Wait()
	}()
	type query struct {
		subject string
		body    []byte
		again   time.Duration
		every   bool
		decode  func([]byte) consumerAnswer
	}
	var queries []query
	resend := func(slot int, after time.Duration) {
		sends.Go(func() {
			timer := time.NewTimer(after)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-sendCtx.Done():
				return
			}
			select {
			case resends <- slot:
			case <-sendCtx.Done():
			}
		})
	}
	send := func(slot int) {
		request, q := &read.requests[slot], queries[slot]
		index := len(request.SendRecords)
		request.SendRecords = append(request.SendRecords, ConsumerReadSend{StartedAt: time.Now().UTC()})
		request.Sends++
		sends.Go(func() {
			message, err := w.conn.RequestWithContext(sendCtx, q.subject, q.body)
			answer := consumerAnswer{err: err}
			if err == nil {
				answer = q.decode(message.Data)
				answer.reply = message.Data
			}
			if consumerAnswered(err) {
				answer.at = time.Now().UTC()
			}
			answer.slot, answer.send = slot, index
			select {
			case answers <- answer:
			case <-sendCtx.Done():
			}
		})
		if index == 0 || q.every {
			resend(slot, q.again)
		}
	}
	waiting := 0
	ask := func(name, object, subject string, body []byte, again time.Duration, every bool, decode func([]byte) consumerAnswer) {
		read.requests = append(read.requests, ConsumerReadRequest{Name: name, StartedAt: time.Now().UTC(), object: object})
		queries = append(queries, query{subject: subject, body: body, again: again, every: every, decode: decode})
		waiting++
		send(len(read.requests) - 1)
	}
	ask("STREAM.INFO", "consumer-stream-info.json", "$JS.API.STREAM.INFO."+bus.Stream, nil, consumerInfoResendEvery, true, func(data []byte) consumerAnswer {
		stream := &streamInfoReply{}
		err := json.Unmarshal(data, stream)
		if err == nil && stream.Error != nil {
			err = stream.Error
		}
		return consumerAnswer{stream: stream, err: err}
	})
	listAgain := cmp.Or(w.listResendAfter, consumerListResendAfter)
	requested := 0
	requestPages := func(through int) {
		for ; requested < through; requested++ {
			offset := requested * consumerListLimit
			name := fmt.Sprintf("CONSUMER.LIST offset %d", offset)
			ask(name, fmt.Sprintf("consumer-list-offset-%d.json", offset), "$JS.API.CONSUMER.LIST."+bus.Stream, fmt.Appendf(nil, `{"offset":%d}`, offset), listAgain, false, func(data []byte) consumerAnswer {
				page := &consumerListPage{request: name, offset: offset}
				err := json.Unmarshal(data, page)
				if err == nil && page.Error != nil {
					err = page.Error
				}
				if err == nil {
					page.count()
				}
				return consumerAnswer{page: page, err: err}
			})
		}
	}
	readInfo := func(consumer string) {
		name := "CONSUMER.INFO " + consumer
		ask(name, fmt.Sprintf("consumer-info-%s.json", consumer), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, nil, consumerInfoResendEvery, true, func(data []byte) consumerAnswer {
			info := &consumerInfoReply{request: name, name: consumer}
			err := json.Unmarshal(data, info)
			switch {
			case err != nil:
			case info.Error != nil && info.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound:
				info.gone = true
			case info.Error != nil:
				err = info.Error
			case info.ConsumerInfo == nil || info.Name != consumer:
				err = errors.New("the answer holds no info of the consumer")
			default:
				info.value = info.ConsumerInfo
			}
			return consumerAnswer{info: info, err: err}
		})
	}
	direct := map[string]bool{}
	var incomplete error
	for waiting > 0 {
		var answer consumerAnswer
		select {
		case answer = <-answers:
		case slot := <-resends:
			request := &read.requests[slot]
			if deadline, bounded := ctx.Deadline(); request.AnsweredAt != nil || bounded && !time.Now().Before(deadline) {
				continue
			}
			if since := time.Since(request.SendRecords[0].StartedAt); !queries[slot].every && since < consumerListGather {
				return read.collect(), errors.Join(incomplete, fmt.Errorf("consumer sample: %s was due again %v after its first send, before the server's %v gather ended", request.Name, since, consumerListGather))
			}
			send(slot)
			continue
		case <-ctx.Done():
			ended := []error{incomplete}
			for _, request := range read.requests {
				if request.AnsweredAt == nil {
					ended = append(ended, fmt.Errorf("%s %s: no answer when the sample ended: %w", bus.Stream, request.Name, ctx.Err()))
				}
			}
			return read.collect(), errors.Join(ended...)
		}
		if answer.at.IsZero() {
			continue
		}
		request := &read.requests[answer.slot]
		request.SendRecords[answer.send].AnsweredAt, request.SendRecords[answer.send].reply = &answer.at, answer.reply
		if request.AnsweredAt != nil {
			continue
		}
		request.AnsweredAt, request.used = &answer.at, answer.send
		waiting--
		if answer.page != nil {
			answer.page.slot = answer.slot
			read.pages = append(read.pages, answer.page)
		}
		if answer.info != nil {
			answer.info.slot = answer.slot
			read.directReads = append(read.directReads, answer.info)
		}
		if answer.err != nil {
			return read.collect(), errors.Join(incomplete, fmt.Errorf("%s %s: %w", bus.Stream, request.Name, answer.err))
		}
		if answer.stream != nil {
			requestPages(max(1, consumerListPages(answer.stream.State.Consumers)))
			continue
		}
		page := answer.page
		if page == nil {
			continue
		}
		if incomplete == nil && len(page.Offline) > 0 {
			incomplete = fmt.Errorf("consumer sample incomplete: %s reported offline consumers", page.request)
		}
		if page.offset < page.Total && page.positions == 0 {
			return read.collect(), errors.Join(incomplete, fmt.Errorf("consumer sample incomplete: %s made no progress toward total %d", page.request, page.Total))
		}
		for _, name := range page.Missing {
			if name != "" && !direct[name] {
				direct[name] = true
				readInfo(name)
			}
		}
		if page.offset == (requested-1)*consumerListLimit && (page.positions >= consumerListLimit || page.Total > requested*consumerListLimit) {
			requestPages(max(requested+1, consumerListPages(page.Total)))
		}
	}
	return read.collect(), incomplete
}

// collect sorts the pages by offset and the direct reads by name, and makes values of their infos,
// each consumer once.
func (r consumerRead) collect() consumerRead {
	slices.SortFunc(r.pages, func(a, b *consumerListPage) int { return cmp.Compare(a.offset, b.offset) })
	slices.SortFunc(r.directReads, func(a, b *consumerInfoReply) int { return strings.Compare(a.name, b.name) })
	seen := map[string]bool{}
	for _, page := range r.pages {
		for _, info := range page.healthy {
			if !seen[info.Name] {
				seen[info.Name] = true
				r.values = append(r.values, info)
			}
		}
	}
	for _, info := range r.directReads {
		if info.value != nil && !seen[info.name] {
			seen[info.name] = true
			r.values = append(r.values, info.value)
		}
	}
	return r
}

// consumerListPage is one CONSUMER.LIST answer to request, which asked for offset, the answer of
// the send the sample used of its request at slot. healthy and positions are set by count on a page
// the server did not refuse.
type consumerListPage struct {
	Total     int                       `json:"total"`
	Offset    int                       `json:"offset"`
	Limit     int                       `json:"limit"`
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                  `json:"missing"`
	Offline   map[string]string         `json:"offline"`
	Error     *jetstream.APIError       `json:"error"`
	slot      int
	request   string
	offset    int
	healthy   []*jetstream.ConsumerInfo
	positions int
}

// count sets healthy, the page's named infos that it does not also list as missing or offline,
// and positions, its distinct names. An all-peers-offline consumer has an info with no name beside
// its missing name, so counting names makes the two one position, as the server counts them.
func (p *consumerListPage) count() {
	held := map[string]bool{}
	for _, name := range p.Missing {
		if name != "" {
			held[name] = true
		}
	}
	for name := range p.Offline {
		if name != "" {
			held[name] = true
		}
	}
	for _, info := range p.Consumers {
		if info == nil || info.Name == "" || held[info.Name] {
			continue
		}
		held[info.Name] = true
		p.healthy = append(p.healthy, info)
	}
	p.positions = len(held)
}

// consumerInfoReply is one CONSUMER.INFO answer of name, a consumer a page answered in missing, to
// request, the answer of the send the sample used of its request at slot: value is the consumer's
// info, or gone is true where the server answered consumer not found.
type consumerInfoReply struct {
	*jetstream.ConsumerInfo
	Error   *jetstream.APIError `json:"error"`
	slot    int
	request string
	name    string
	gone    bool
	value   *jetstream.ConsumerInfo
}

// probeRoutes asks each route the run uses of the first generation of each listener and of
// Dispatch ("The routes each build serves"), and records the answers. It asks no route of the
// probe, which serves /metrics alone and starts after it.
func (w *loadWorkload) probeRoutes(ctx context.Context) error {
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programProbe || len(program.Generations) == 0 {
			continue
		}
		generation := program.Generations[0]
		if w.children[generation.InstanceID] == nil {
			continue
		}
		routes := []RouteProbeSpec{
			{Method: http.MethodGet, Path: "/metrics"},
			{Method: http.MethodPost, Path: "/v1/interests/subscribe"},
			{Method: http.MethodPost, Path: "/v1/messages/send"},
			{Method: http.MethodPost, Path: "/v1/messages/publish"},
			{Method: http.MethodPost, Path: "/v1/roles/set"},
		}
		if program.Program == programDispatch {
			routes = []RouteProbeSpec{{Method: http.MethodGet, Path: "/api/v1/references/questions"}, {Method: http.MethodGet, Path: "/api/v2/references/questions"}}
		}
		results, err := ProbeRoutes(ctx, w.opts.HTTP, "http://"+generation.Address, routes)
		if err != nil {
			return err
		}
		for _, route := range results {
			w.routes = append(w.routes, map[string]any{"build": program.Program, "method": route.Method,
				"path": route.Path, "status": route.Status, "served": route.Served, "not_served": route.NotServed, "error": nil})
			if route.NotServed {
				w.notRun = append(w.notRun, map[string]any{"name": "not_served", "build": program.Program,
					"route": route.Path, "before_counters": w.beforeCounters[program.Program]})
			}
		}
		if program.Program == programDispatch {
			path, err := ResolveQuestionMapRoute(results)
			if err != nil {
				if !w.beforeCounters[program.Program] {
					return err
				}
				w.questionURL = ""
			} else {
				w.questionURL = "http://" + generation.Address + path
			}
		}
	}
	return w.emit(ctx, "route_probe", w.routes)
}

func (w *loadWorkload) sections(cluster map[string]any) LoadSections {
	w.sampleMu.Lock()
	processes := w.processSnapshot()
	w.sampleMu.Unlock()
	w.recordMu.Lock()
	sections := LoadSections{
		Cluster: workloadRaw(cluster), Programs: workloadRaw(w.programs),
		ProgramsNotRun: workloadRaw([]any{map[string]any{"program": programDispatch, "mode": "redeliver-webhooks",
			"reason": "the workload does not start a GitHub hook-deliveries API stand-in"}}),
		Routes: workloadRaw(w.routes), NotRun: workloadRaw(w.notRun),
		Phases: workloadRaw(w.phases), Steps: workloadRaw(w.steps),
		ConsumerReads: workloadRaw(w.consumerReads), Processes: workloadRaw(processes),
		Events: workloadRaw(w.events), Faults: workloadRaw(w.faults), Drives: workloadRaw(w.drives),
	}
	w.recordMu.Unlock()
	if w.audit != nil && w.audit.engine != nil {
		sections.Audit = workloadRaw(w.audit.engine.Record())
	}
	if w.evaluator != nil && w.evaluator.started {
		sections.Evaluator = workloadRaw(w.evaluator.engine.Record())
	}
	if w.replay != nil {
		sections.Replay = workloadRaw(w.replay)
	}
	if len(w.setup) > 0 {
		sections.Setup = workloadRaw(w.setup)
	}
	if w.native != nil {
		if margin := w.native.marginRecord(); margin != nil {
			sections.Margin = workloadRaw(margin)
		}
	}
	return sections
}

// SetupHook is a step another side adds to a load run's setup (RegisterSetupHook). It runs once in
// a run, after the first generation of each listener and of Dispatch is ready, and before anything
// else the harness does stores a message on the notification stream: the route probe, the probe's
// start, the rule evaluator's start, Dispatch's seed and every session start. Its error ends the
// run, and the record's setup section keeps it.
type SetupHook func(ctx context.Context, s *SetupContext) error

// NamedSetupHook is a setup hook with the name that its entry of the record's setup section and
// its error carry.
type NamedSetupHook struct {
	Name string
	Hook SetupHook
}

var setupHooks struct {
	sync.RWMutex
	hooks []NamedSetupHook
}

// RegisterSetupHook adds hook, under name, to the setup of every load run, after the hooks
// registered before it, so the hooks run in Go's init order. It panics on an empty name, a nil hook
// or a name already registered, as a registration at init does.
func RegisterSetupHook(name string, hook SetupHook) {
	setupHooks.Lock()
	defer setupHooks.Unlock()
	if name == "" || hook == nil || slices.ContainsFunc(setupHooks.hooks, func(h NamedSetupHook) bool { return h.Name == name }) {
		panic("setup hook: empty or duplicate registration: " + name)
	}
	setupHooks.hooks = append(setupHooks.hooks, NamedSetupHook{Name: name, Hook: hook})
}

// setupHooksOf is the setup hooks of a run whose runtime options add extra: the registered ones in
// registration order, then extra in its order. It refuses a hook of extra with no name or no
// function, and one whose name another hook of the run has.
func setupHooksOf(extra []NamedSetupHook) ([]NamedSetupHook, error) {
	setupHooks.RLock()
	hooks := slices.Clone(setupHooks.hooks)
	setupHooks.RUnlock()
	for _, hook := range extra {
		if hook.Name == "" || hook.Hook == nil {
			return nil, fmt.Errorf("load workload: setup hook %q has no name or no function", hook.Name)
		}
		if slices.ContainsFunc(hooks, func(h NamedSetupHook) bool { return h.Name == hook.Name }) {
			return nil, fmt.Errorf("load workload: two setup hooks are named %s", hook.Name)
		}
		hooks = append(hooks, hook)
	}
	return hooks, nil
}

// SetupContext is what a setup hook is given: the run file, the harness's own NATS access, and a
// way to add the hook's evidence to its entry of the record's setup section.
type SetupContext struct {
	// Run is the run file as the driver applies it, each default applied: EffectiveRun.Run, which
	// the record keeps as run.effective. Its slices and maps are the run's own, which a hook reads
	// and never changes.
	Run RunFile
	// JetStream is the harness's own JetStream client on Conn, the one that made the notification
	// stream (bus.Stream) and reads it.
	JetStream jetstream.JetStream
	// Conn is the harness's admin connection, as harness-admin, to the run's observer server.
	Conn *nats.Conn

	mu       sync.Mutex
	evidence []EventEvidence
}

// AddEvidence adds value, as JSON, to the hook's entry of the record's setup section under kind, at
// the time of the call; a value JSON cannot encode is recorded as its encoding error. A hook may
// call it from any of its goroutines until it returns; what it adds after that is not recorded.
func (s *SetupContext) AddEvidence(kind string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evidence = append(s.evidence, newEvidence(time.Now().UTC(), kind, value))
}

// SetupRecord is one setup hook's entry in the record's setup section: its name, when it started
// and ended, the evidence it added, and its error, null where it passed.
type SetupRecord struct {
	Name      string          `json:"name"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
	Evidence  []EventEvidence `json:"evidence"`
	Error     *string         `json:"error"`
}

// runSetupHooks runs each setup hook of the run once, in order (setupHooksOf), and records each in
// the setup section. The first that fails ends the step, with an error that names it.
func (w *loadWorkload) runSetupHooks(ctx context.Context) error {
	for _, hook := range w.setupHooks {
		s := &SetupContext{Run: w.oc.Run.Run, JetStream: w.js, Conn: w.conn}
		record := SetupRecord{Name: hook.Name, StartedAt: time.Now().UTC()}
		err := hook.Hook(ctx, s)
		record.EndedAt = time.Now().UTC()
		s.mu.Lock()
		record.Evidence = append([]EventEvidence{}, s.evidence...)
		s.mu.Unlock()
		if err != nil {
			record.Error = new(err.Error())
		}
		w.setup = append(w.setup, record)
		if err != nil {
			return fmt.Errorf("load workload: setup hook %s: %w", hook.Name, err)
		}
	}
	return nil
}

// SessionIdentitySource is what another side adds to reserve the sessions its makers start during a
// load run (RegisterSessionIdentitySource): for the run as the driver applies it, how many session
// ids it reserves under each prefix. prepareCluster gives each reserved id its NATS user before any
// server starts, so that no measured phase reloads the authorization to admit a session.
type SessionIdentitySource func(run *EffectiveRun) (map[string]int, error)

// namedSessionIdentitySource is a registered source with the name its refusals carry.
type namedSessionIdentitySource struct {
	name   string
	source SessionIdentitySource
}

var sessionIdentitySources struct {
	sync.RWMutex
	sources []namedSessionIdentitySource
}

// RegisterSessionIdentitySource adds source, under name, to every load run, after the sources
// registered before it. It panics on an empty name, a nil source or a name already registered, as
// a registration at init does.
func RegisterSessionIdentitySource(name string, source SessionIdentitySource) {
	sessionIdentitySources.Lock()
	defer sessionIdentitySources.Unlock()
	if name == "" || source == nil || slices.ContainsFunc(sessionIdentitySources.sources, func(s namedSessionIdentitySource) bool { return s.name == name }) {
		panic("session identity source: empty or duplicate registration: " + name)
	}
	sessionIdentitySources.sources = append(sessionIdentitySources.sources, namedSessionIdentitySource{name: name, source: source})
}

// sessionIdentityReservation is the ids one source reserved under one prefix: count of them, of
// which the run has given taken.
type sessionIdentityReservation struct {
	source       string
	count, taken int
}

// sessionIdentitiesOf is every registered source's reservations for run, by prefix, each source
// asked in registration order. It refuses, naming the source, a source's error, a prefix whose ids
// no session could hold (one that is no single subject token, natsgrant.SessionToken, or that no
// session consumer can be named after, bus.SessionConsumerName), a count below 0, and a prefix
// two sources reserve.
func sessionIdentitiesOf(run *EffectiveRun) (map[string]sessionIdentityReservation, error) {
	sessionIdentitySources.RLock()
	defer sessionIdentitySources.RUnlock()
	reservations := map[string]sessionIdentityReservation{}
	for _, source := range sessionIdentitySources.sources {
		counts, err := source.source(run)
		if err != nil {
			return nil, fmt.Errorf("load workload: session identity source %s: %w", source.name, err)
		}
		for prefix, count := range counts {
			if _, ok := bus.SessionConsumerName(prefix); !ok || !natsgrant.SessionToken(prefix) {
				return nil, fmt.Errorf("load workload: session identity source %s: prefix %q cannot begin a session id", source.name, prefix)
			}
			if count < 0 {
				return nil, fmt.Errorf("load workload: session identity source %s: prefix %q has count %d, below 0", source.name, prefix, count)
			}
			if other, ok := reservations[prefix]; ok {
				return nil, fmt.Errorf("load workload: session identity sources %s and %s both reserve prefix %q", other.source, source.name, prefix)
			}
			reservations[prefix] = sessionIdentityReservation{source: source.name, count: count}
		}
	}
	return reservations, nil
}

// sessionIdentityID is the id of the nth session reserved under prefix, numbered from 1 as the
// register events' sessions are.
func sessionIdentityID(prefix string, n int) string {
	return fmt.Sprintf("%s-%08d", prefix, n)
}

// refuseReserved refuses id, a session the run names itself, where a source reserved it too: two
// sessions under one id would share one user and one registration. Only the prefix before id's
// last hyphen can have reserved it, since a reserved id ends in a hyphen and its number alone.
func refuseReserved(reservations map[string]sessionIdentityReservation, id string) error {
	i := strings.LastIndexByte(id, '-')
	if i < 0 {
		return nil
	}
	prefix := id[:i]
	reservation, ok := reservations[prefix]
	if !ok {
		return nil
	}
	if n, err := strconv.Atoi(id[i+1:]); err != nil || n < 1 || n > reservation.count || sessionIdentityID(prefix, n) != id {
		return nil
	}
	return fmt.Errorf("load workload: session identity source %s reserves %s, which the schedule, a register event or the probe names already", reservation.source, id)
}

// sessionIdentityPool gives each reserved id to one session start alone (next). mu guards the
// reservations' counts.
type sessionIdentityPool struct {
	mu       sync.Mutex
	prefixes map[string]sessionIdentityReservation
}

// next is the next id of prefix that no call has given. A prefix no source reserved, and one whose
// ids are all given, answer an error naming it, before any session registers under an id that has
// no user.
func (p *sessionIdentityPool) next(prefix string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	reservation, ok := p.prefixes[prefix]
	if !ok {
		return "", fmt.Errorf("load workload: no session identity source reserved prefix %q", prefix)
	}
	if reservation.taken == reservation.count {
		return "", fmt.Errorf("load workload: session identity prefix %q has given each of the %d ids source %s reserved", prefix, reservation.count, reservation.source)
	}
	reservation.taken++
	p.prefixes[prefix] = reservation
	return sessionIdentityID(prefix, reservation.taken), nil
}

// storeServerLogs stores each NATS server's log, and on a native run each replica's, that exists
// as an artifact of its own file name.
func (w *loadWorkload) storeServerLogs(ctx context.Context, _ []ProcessOutput, execution *ExecutionRecord) []FailureRecord {
	var failures []FailureRecord
	var logs []string
	for _, server := range w.opts.Servers {
		if server.LogFile != "" {
			logs = append(logs, server.LogFile)
		}
	}
	for _, id := range w.startedReplicas() {
		logs = append(logs, w.replicaLog(id))
	}
	for _, file := range logs {
		if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
			continue
		}
		artifacts, missing, found := w.oc.Recorder.storeArtifacts(ctx, filepath.Dir(file), []string{filepath.Base(file)})
		execution.Artifacts = append(execution.Artifacts, artifacts...)
		execution.MissingArtifacts = append(execution.MissingArtifacts, missing...)
		failures = append(failures, found...)
		for _, name := range missing {
			failures = append(failures, FailureRecord{Kind: "missing_artifact", Detail: name})
		}
	}
	return failures
}

// shutdownEvidence stores the programs-stopped hook record through the execution's artifacts,
// since the recorder refuses ordinary event parts once finalization has claimed the end. On a
// native run it first ends each replica still running, which no child sweep of the recorder
// reaches, since each runs in a container of its own, reads each partition's largest counts from
// the replicas' logs (recordFanoutMaxima), stores the trace of every request
// the replicas sent as an artifact (finishRequestTrace), and last, once the observers' hooks have
// run, puts the launcher's admission record into the cluster section (finishNativeRecord).
func (w *loadWorkload) shutdownEvidence(ctx context.Context, outputs []ProcessOutput, execution *ExecutionRecord, load *LoadSections) []FailureRecord {
	var failures []FailureRecord
	if w.native != nil {
		failures = append(failures, w.stopNativeReplicas(ctx)...)
		failures = append(failures, w.recordFanoutMaxima()...)
		if w.native.trace != nil {
			failures = append(failures, w.finishRequestTrace(ctx)...)
			artifacts, missing, found := w.oc.Recorder.storeArtifacts(ctx, w.oc.WorkDir, []string{fanoutTraceFile})
			execution.Artifacts = append(execution.Artifacts, artifacts...)
			execution.MissingArtifacts = append(execution.MissingArtifacts, missing...)
			failures = append(failures, found...)
			for _, path := range missing {
				failures = append(failures, FailureRecord{Kind: "missing_artifact", Detail: path})
			}
		}
	}
	if err := w.stopObservers(ctx); err != nil {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: new(time.Now().UTC())})
	}
	if w.shutdownHooks != nil {
		const name = "driver-programs-stopped.json"
		if err := os.WriteFile(filepath.Join(w.oc.WorkDir, name), workloadRaw(w.shutdownHooks), 0o600); err != nil {
			failures = append(failures, FailureRecord{Kind: "artifact", Detail: name + ": " + err.Error()})
		}
		artifacts, missing, found := w.oc.Recorder.storeArtifacts(ctx, w.oc.WorkDir, []string{name})
		execution.Artifacts = append(execution.Artifacts, artifacts...)
		execution.MissingArtifacts = append(execution.MissingArtifacts, missing...)
		failures = append(failures, found...)
		for _, path := range missing {
			failures = append(failures, FailureRecord{Kind: "missing_artifact", Detail: path})
		}
	}
	failures = append(failures, w.storeServerLogs(ctx, outputs, execution)...)
	if w.native != nil {
		failures = append(failures, w.finishNativeRecord(ctx, load)...)
	}
	if load != nil {
		w.recordMu.Lock()
		load.Programs = workloadRaw(w.programs)
		w.recordMu.Unlock()
	}
	return failures
}

// stopObservers is shared by audit drain and finalization so cleanup hooks run once while their
// connections can still observe the programs' final requests and acknowledgements. Only the call
// that ran the hooks answers their errors, so an audit run, whose drain runs first and reports
// them, does not record them a second time at its shutdown evidence.
func (w *loadWorkload) stopObservers(ctx context.Context) (err error) {
	w.shutdownOnce.Do(func() {
		w.shutdownHooks, err = w.runDriverHooks(ctx, MomentProgramsStopped, "")
		w.closeObserver()
		if w.native != nil {
			w.native.closeStores()
		}
		if w.conn != nil {
			w.conn.Close()
		}
		err = errors.Join(err, w.driver().end())
	})
	return err
}

// Run runs the load workload under rec, its original recorder, until its work deadline, which
// lies DeadlineReserve before the attempt's. It runs the hooks of the run's observers at each of
// the driver's moments (DriverMoment), and records the workload cut once the hooks before the end
// stop return, before run_end_stop; a run that ends before then records its cut when it ends. The
// run is cut short where its work reached the deadline reserve while ctx lives, and stalled, its
// work ended, where it wrote no event part for its progress bound (watchProgress).
func (w *loadWorkload) Run(ctx context.Context, rec *AttemptRecorder) (out LoadOutcome, runErr error) {
	if rec != w.oc.Recorder {
		return out, errors.New("load workload: a workload belongs to its original recorder")
	}
	out.ShutdownEvidence = w.shutdownEvidence
	reserve := rec.DeadlineAt.Add(-DeadlineReserve)
	deadline, cancel := context.WithDeadline(ctx, reserve)
	defer cancel()
	workCtx, stall := context.WithCancelCause(deadline)
	w.lastPart.Store(time.Now().UnixNano())
	var watch sync.WaitGroup
	watch.Go(func() { w.watchProgress(workCtx, w.opts.ProgressBound, stall) })
	var cluster map[string]any
	defer func() {
		// A stall the watch found before this stop is the run's failure, and the step's error is
		// only its cancellation.
		stall(nil)
		watch.Wait()
		if stuck := (noProgress{}); errors.As(context.Cause(workCtx), &stuck) {
			out.Stalled, runErr = true, stuck
		}
		ended := time.Now().UTC()
		if out.WorkloadCutAt.IsZero() {
			out.WorkloadCutAt = ended
		}
		if cluster == nil {
			cluster = w.nativeCluster()
		}
		out.Sections = w.sections(cluster)
		if !ended.Before(reserve) && ctx.Err() == nil {
			out.CutShort = true
			if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
				runErr = nil
			}
		}
		// A hook registered outside Prepare that no moment reported fails the run here, after the cut
		// short above, which forgives only the deadline's own error.
		runErr = errors.Join(runErr, w.driver().end())
		endCtx, endCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_, _, answerErr := w.writeAnswers(endCtx, nil)
		endCancel()
		runErr = errors.Join(runErr, answerErr)
		summary, err := SummarizeR3(EndRecord{LoadSections: &out.Sections})
		if err != nil {
			runErr = errors.Join(runErr, err)
		} else {
			runErr = errors.Join(runErr, w.emit(ctx, "r3_summary", summary))
		}
	}()
	if err := workCtx.Err(); err != nil {
		return out, err
	}
	if err := w.readCorpus(workCtx); err != nil {
		return out, err
	}
	var err error
	// The rule evaluator scrapes the listener's, Dispatch's and the probe's /metrics, none of which a
	// native run starts, so a native run prepares none.
	if w.native == nil {
		if err := w.prepareEvaluator(workCtx); err != nil {
			return out, err
		}
	}
	// A return before the run's end stops the evaluator as the run's end does.
	defer func() {
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), evaluatorStopBound)
		defer cancelStop()
		runErr = errors.Join(runErr, w.evaluator.stop(stopCtx))
	}()
	cluster, err = w.prepareCluster(workCtx)
	if err != nil {
		return out, err
	}
	// A native run reads each route's round trip once its cluster serves. A gate-only run ends once
	// each server's addresses were reached from the driver and each replica's container, before
	// the broker, any program and any phase.
	if w.native != nil {
		routesErr := w.readRoutes(workCtx)
		if w.native.run.GateOnly {
			return out, errors.Join(routesErr, w.reachNATSServers(workCtx))
		}
		if routesErr != nil {
			return out, routesErr
		}
	}
	broker, _, err := w.startBroker()
	if err != nil {
		return out, err
	}
	defer broker.Close()
	if w.oc.Run.Dispatch {
		if err := w.startPostgres(workCtx); err != nil {
			return out, err
		}
	}
	// The audit run's readiness and quiet point come before any program makes a JetStream call.
	if w.oc.Run.Run.Audit != nil {
		err := w.startAudit(workCtx)
		defer w.audit.close()
		if err != nil {
			return out, err
		}
	}
	// The servers serve and no program generation has started. The broker stand-in, Postgres and
	// the audit's quiet point come first, so that the audit counts every request an observer makes
	// from here on, and none of them makes a NATS call an observer would see.
	if err := w.moment(workCtx, MomentServersServe, ""); err != nil {
		return out, err
	}
	// A run whose first phase starts warm starts fan-out only on that phase's restored stores
	// (warmStart); every other native run starts it here, on the stores its setup made. Before
	// either, with no load on the cluster, the driver measures what a replica's proxy adds to the
	// copy acknowledgements it times (ProxyAdded).
	if w.native != nil {
		if err := w.measureProxyAdded(workCtx); err != nil {
			return out, err
		}
		start := w.startNativeReplicas
		if len(w.native.run.Warm) > 0 && w.native.run.Warm[0] {
			start = w.startRequestTrace
		}
		if err := start(workCtx); err != nil {
			return out, err
		}
	}
	for _, program := range w.oc.Run.Run.Programs {
		// The probe starts after the setup hooks and the route probe, below; a native run's
		// fanoutproto replicas have started above.
		if program.Program == programProbe || program.Program == programFanout || (program.Program == programDispatch && !w.oc.Run.Dispatch) {
			continue
		}
		if len(program.Generations) == 0 {
			return out, errors.New("load workload: program has no generation")
		}
		_, err := w.startProgram(workCtx, program, program.Generations[0])
		if err != nil {
			return out, err
		}
	}
	// The setup hooks run here, as one step: once the first generation of each listener and of
	// Dispatch is ready, and before the route probe, which posts to the listeners' send and publish
	// routes, the probe's start, the rule evaluator's start, Dispatch's seed and every session
	// start. So a message a hook stores comes before every message the rest of the run stores on
	// the notification stream.
	if err := w.runSetupHooks(workCtx); err != nil {
		return out, err
	}
	if err := w.probeRoutes(workCtx); err != nil {
		return out, err
	}
	// The probe's first generation registers its sessions and sends through a listener, so it
	// starts after the setup hooks and the route probe, and before the rule evaluator, which reads
	// its /metrics at its start.
	if w.probeControl != nil {
		if _, err := w.probeControl.StartNext(workCtx); err != nil {
			return out, err
		}
	}
	// Every first generation answers. An observer reads its own start of the generations here,
	// before the rule evaluator's start reads their /metrics and before any load.
	if err := w.moment(workCtx, MomentFirstGenerationsReady, ""); err != nil {
		return out, err
	}
	if w.evaluator != nil {
		if err := w.startEvaluator(workCtx); err != nil {
			return out, err
		}
	}
	if w.oc.Run.Dispatch {
		if err := w.seedDispatch(workCtx); err != nil {
			return out, err
		}
	}
	if err := w.sampleProcesses(workCtx); err != nil {
		return out, err
	}
	profiles, err := w.profilesFile()
	if err != nil {
		return out, err
	}
	// A return before the run's end leaves the sessions as the run's end does.
	defer w.abandonSessions()
	for phaseIndex, phase := range w.oc.Run.Phases {
		if w.native != nil {
			if err := w.switchDecisionTrace(workCtx, phaseIndex, phase); err != nil {
				return out, err
			}
		}
		if err := w.moment(workCtx, MomentPhaseStart, phase.Name); err != nil {
			return out, err
		}
		for stepIndex, resolved := range phase.Profiles {
			// Resolve from the committed source again rather than accepting a
			// target record as proof that load was actually offered.
			axes := map[string]float64{}
			if phaseIndex < len(w.oc.Run.Run.Phases) {
				for name, multiplier := range w.oc.Run.Run.Phases[phaseIndex].Axes {
					if name != questionMapAxis || multiplier != 0 {
						axes[name] = multiplier
					}
				}
			}
			profile, err := ResolveProfile(profiles, resolved.Version, resolved.Scale, axes)
			if err != nil {
				return out, err
			}
			duration := phase.Duration
			if phase.StepDuration > 0 {
				duration = phase.StepDuration
			}
			duration += phase.Ramp
			schedule, err := w.opts.Schedule(profile, w.oc.Run.Run.Seed, duration)
			if err != nil {
				return out, err
			}
			if resolved.Axes.QuestionMapPerS.Value == 0 {
				profile.Axes.QuestionMapPerS.Value = 0
				schedule.QuestionMaps = nil
			}
			out.LoadOffered = true
			last := phaseIndex == len(w.oc.Run.Phases)-1 && stepIndex == len(phase.Profiles)-1
			if err := w.runStep(workCtx, phase, stepIndex, profile, schedule, last); err != nil {
				return out, err
			}
		}
	}
	// The last phase's producers stopped with its last step's schedule, and that step settled.
	w.publishSettle(workCtx)
	if err := w.moment(workCtx, MomentProducersStopped, ""); err != nil {
		return out, err
	}
	if err := w.sampleProcesses(workCtx); err != nil {
		return out, err
	}
	if err := w.moment(workCtx, MomentBeforeEndStop, ""); err != nil {
		return out, err
	}
	// The workload cut: once every observer's settle is done, before the sessions end and the end
	// stop (README "Finalization", step 1).
	out.WorkloadCutAt = time.Now().UTC()
	w.abandonSessions()
	// The evaluator's last read and its stop come before the end stop ends the programs it scrapes.
	evaluatorErr := w.evaluator.stop(workCtx)
	if w.audit != nil {
		return out, errors.Join(evaluatorErr, w.finishAudit(workCtx))
	}
	return out, errors.Join(evaluatorErr, w.runEndStop(workCtx))
}

// abandonSessions ends the run's session driver, once, and stops no session
// (ListenerSessions.Abandon): it hands back no role and deletes no session, since the cluster ends
// with the run's Job, so a stop would serve nothing. It is nothing where no step made the driver or
// the driver has already ended. A run whose driver is observed keeps the abandoned sessions for
// the record so far (recordedSessions).
func (w *loadWorkload) abandonSessions() {
	if sessions := w.sessions; sessions != nil {
		w.recordMu.Lock()
		w.sessions = nil
		if w.driver().observed() {
			w.abandoned = sessions
		}
		w.recordMu.Unlock()
		sessions.Abandon()
	}
}

// currentSessions is the run's sessions while a step's driver runs, nil before the first step and
// once the run abandoned them; a driver view reads them from an observer's goroutine.
func (w *loadWorkload) currentSessions() *workloadSessions {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	return w.sessions
}

// recordedSessions is the run's sessions as the record so far reads them (DriverView.Record): the
// running ones, and once the run abandoned them, the abandoned ones, whose frames, registrations,
// arrivals, specs and ledger stay as they were at the cut; nil before the first step.
func (w *loadWorkload) recordedSessions() *workloadSessions {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	if w.sessions != nil {
		return w.sessions
	}
	return w.abandoned
}

// workloadSessionConcurrency bounds the listener's parallel session starts and role binds, so
// 2,169 sessions start well within the ramp without saturating NATS JetStream consumer creation.
const workloadSessionConcurrency = 4

// startConcurrency is how many of a step's session starts, carries and role binds run at once:
// nativeStartConcurrency on a native run, workloadSessionConcurrency on the listener.
func (w *loadWorkload) startConcurrency() int {
	if w.native != nil {
		return nativeStartConcurrency
	}
	return workloadSessionConcurrency
}

// maxDropConcurrency is the most stops of a step's drops knob drop_concurrency lets run at once.
const maxDropConcurrency = 64

// dropConcurrency is knob drop_concurrency of knobs: how many of the sessions a step drops stop at
// once, an integer from 1 to maxDropConcurrency, and the run's start concurrency, def, where knobs
// name none (README "Knobs").
func dropConcurrency(knobs map[string]any, def int) (int, error) {
	value, ok := knobs["drop_concurrency"]
	if !ok {
		return def, nil
	}
	n, err := knobCount(value)
	if err != nil || n < 1 || n > maxDropConcurrency {
		return 0, fmt.Errorf("%v is not an integer from 1 to %d", value, maxDropConcurrency)
	}
	return n, nil
}

// workloadDriver is the session driver a load run's sessions run on, the listener's or the native
// path's: Sessions and SessionConnections, the role binds, keep-alive interval and record period
// the workload sets, and the records it reads.
type workloadDriver interface {
	Sessions
	SessionConnections
	BindRole(ctx context.Context, sessionID, role string) error
	SetRegistrationInterval(sessionID string, d time.Duration) error
	Stops() []StopTranscript
	ResetRecords()
	Disconnected(sessionID string) (bool, error)
	Abandon()
	Arrivals() []RelayFrameArrival
	driverLedger() DriverLedger
	connectionGapRecords() ([]ConnectionGap, []SubscriptionDrop)
}

// workloadSessions is the run's sessions, which carry from step to step. mu guards specs, roles,
// registrations, step, preparing, dropStops and the starts' times, since the schedule starts
// sessions and binds roles concurrently (StartConcurrency).
type workloadSessions struct {
	workloadDriver
	work    *loadWorkload
	mu      sync.Mutex
	plugins []sessionPlugin
	// specs is each running session's spec as its schedule gave it, with its assigned listener.
	specs         map[string]SessionSpec
	roles         map[string]string
	registrations int
	// step is how the current step came by its sessions, and preparing is whether its schedule's
	// clock has yet to start: the starts before it are the step's own, the starts after it churn.
	step      stepSessions
	preparing bool
	// dropStops is the stops of the sessions the current step dropped, which its record period,
	// begun after them, does not hold; the phase record's session_stops holds them before the
	// record period's own.
	dropStops []StopTranscript
	// startsBegan and startsEnded are when the first of the current step's starts and carries
	// before its clock began and the last ended, and startMS each one's time (sessionStart).
	startsBegan, startsEnded time.Time
	startMS                  []float64
}

// SessionStartRecord is how a step started its sessions before its clock, the phase record's
// session_start (README "The native driver"): the most starts and carries it ran at once, how many
// sessions it started or carried, when the first began and the last ended and that span in
// seconds, their rate a second over it, each one's time, and on a native step its wait for fan-out
// after them (CatchUpRecord), null on the listener and where the step ended before it.
type SessionStartRecord struct {
	Concurrency int            `json:"concurrency"`
	Sessions    int            `json:"sessions"`
	BeganAt     *time.Time     `json:"began_at"`
	EndedAt     *time.Time     `json:"ended_at"`
	DurationS   float64        `json:"duration_s"`
	PerS        *float64       `json:"per_s"`
	Latency     LatencySummary `json:"latency"`
	CatchUp     *CatchUpRecord `json:"catch_up"`
}

// sessionStart is the current step's SessionStartRecord, its starts run at most concurrency at
// once.
func (s *workloadSessions) sessionStart(concurrency int) SessionStartRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := SessionStartRecord{Concurrency: concurrency, Sessions: s.step.Started + s.step.Carried, Latency: latencySummary(slices.Clone(s.startMS))}
	if !s.startsBegan.IsZero() {
		began, ended := s.startsBegan.UTC(), s.startsEnded.UTC()
		r.BeganAt, r.EndedAt, r.DurationS = &began, &ended, ended.Sub(began).Seconds()
		if r.DurationS > 0 {
			r.PerS = new(float64(r.Sessions) / r.DurationS)
		}
	}
	return r
}

// timeStart keeps the time of a start or carry of the step's preparation that began at began and
// ends now.
func (s *workloadSessions) timeStart(began time.Time) {
	ended := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.preparing {
		return
	}
	if s.startsBegan.IsZero() || began.Before(s.startsBegan) {
		s.startsBegan = began
	}
	if ended.After(s.startsEnded) {
		s.startsEnded = ended
	}
	s.startMS = append(s.startMS, float64(ended.Sub(began))/float64(time.Millisecond))
}

func (s *workloadSessions) admitter() (frameAdmitter, bool) {
	admitter, ok := s.workloadDriver.(frameAdmitter)
	return admitter, ok
}

// stepSessions is how a step came by its sessions, the phase record's "sessions": how many it
// carried from the step before, started and dropped before its schedule's clock started, and when
// the stops of its drops began and ended. A step's drops end before its window, so no window
// counts one among its session ends.
type stepSessions struct {
	Carried        int        `json:"carried"`
	Started        int        `json:"started"`
	Dropped        int        `json:"dropped"`
	DropsStartedAt *time.Time `json:"drops_started_at"`
	DropsEndedAt   *time.Time `json:"drops_ended_at"`
}

// keepAliveInterval is how long a session whose schedule registers it every interval goes with no
// registration before it registers on its own (registerEvery). The schedule's registrations are the
// profile's registrations_per_s; the session's own registration keeps it live where the schedule
// leaves a gap, between steps, during a step's preparation and during the settle. It is sent after
// 1.5 intervals with no registration, so a session its schedule registers on time sends none, while
// that is at most keepAliveBound. Past it, as where a phase multiplies live_sessions apart from
// registrations_per_s, the session sends the plugin's heartbeat every DefaultRegistrationInterval
// instead, as a real session does, and so stays live through a missed one. An interval of 0 stays
// 0: the driver's DefaultRegistrationInterval.
func keepAliveInterval(interval time.Duration) time.Duration {
	if keep := interval * 3 / 2; keep <= keepAliveBound {
		return keep
	}
	return DefaultRegistrationInterval
}

// keepAliveBound is the listener's live window less one plugin heartbeat. contracts.SessionLiveWindow
// is the value session.LiveWindow, the listener's ENVOY_SESSION_LIVE_WINDOW default, is defined as.
const keepAliveBound = contracts.SessionLiveWindow - DefaultRegistrationInterval

// StartSession starts spec's session, on the listener its number places it on, as the plugin
// knobs.session_plugins offers at that number, with the keep-alive interval of its schedule's
// interval. A session that runs from an earlier step is not started again but reconciled with spec
// (carrySession).
func (s *workloadSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	began := time.Now()
	if digits, ok := strings.CutPrefix(spec.ID, scheduleSessionPrefix); ok {
		number, err := strconv.Atoi(digits)
		if err != nil {
			return err
		}
		if len(s.plugins) != 0 {
			plugin := s.plugins[number%len(s.plugins)]
			spec.Plugin, spec.PluginVersion = plugin.Plugin, plugin.PluginVersion
		}
		// A session's place among the listeners' shares is its number times the golden ratio's
		// conjugate, modulo 1. The places of sessions 0 to n-1 spread evenly over [0, 1) for every
		// n, so each listener's share holds within a few sessions at every scale, and a session
		// keeps its listener as a stepped run's population grows or shrinks.
		position, cumulative := math.Mod(float64(number)*0.6180339887498949, 1), 0.0
		for _, share := range s.work.oc.Run.Run.Sessions {
			cumulative += share.Share
			if position >= cumulative {
				continue
			}
			for _, replica := range s.work.liveReplicas() {
				if replica.MachineID == share.MachineID {
					spec.Listener = replica.InstanceID
					break
				}
			}
			break
		}
	}
	if native := s.work.native; native != nil && len(spec.Contexts) == 0 {
		spec.Contexts = native.contextsFor(spec.ID)
	}
	s.mu.Lock()
	current, carried := s.specs[spec.ID]
	s.mu.Unlock()
	if carried {
		if err := s.carrySession(ctx, current, spec); err != nil {
			return err
		}
		s.timeStart(began)
		return nil
	}
	start := spec
	start.RegistrationInterval = keepAliveInterval(spec.RegistrationInterval)
	if err := retryTransientListener(ctx, func() error { return s.workloadDriver.StartSession(ctx, start) }); err != nil {
		return err
	}
	s.mu.Lock()
	s.specs[spec.ID] = spec
	if s.preparing {
		s.step.Started++
		s.work.progress.started()
	}
	s.mu.Unlock()
	s.timeStart(began)
	s.work.tracker.RecordSessionStart(time.Now().UTC())
	s.work.ledger.PutSession(SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: SessionLive, ValidRow: true})
	// A session that starts again under its id, as churn starts it, claims again each role it
	// held, as a resumed client claims its own: its stop handed them back, and the role binds of
	// the schedule skip a role its holder already holds.
	s.mu.Lock()
	var held []string
	for role, holder := range s.roles {
		if holder == spec.ID {
			held = append(held, role)
		}
	}
	s.mu.Unlock()
	slices.Sort(held)
	for _, role := range held {
		if err := s.workloadDriver.BindRole(ctx, spec.ID, role); err != nil {
			return err
		}
	}
	return nil
}

// carrySession reconciles a session that runs from an earlier step, whose spec is current, with
// spec, the step's: it moves the session to spec's listener, and changes its answer policy and its
// keep-alive interval, where they differ. It keeps the session's topics: the schedule's
// registrations draw them anew, and a registration that narrows them is the costly call, a change
// of the session consumer's filter. No session starts, so the tracker records no start.
func (s *workloadSessions) carrySession(ctx context.Context, current, spec SessionSpec) error {
	if spec.Listener != current.Listener && s.work.native == nil {
		if err := s.MoveSession(ctx, spec.ID, spec.Listener); err != nil {
			return err
		}
	}
	// A native session's contexts are its step's plan's: they follow the step's audiences.
	if reshape, ok := s.workloadDriver.(interface {
		ReshapeContexts(context.Context, SessionSpec) error
	}); ok && !slices.EqualFunc(spec.Contexts, current.Contexts, sameSessionContext) {
		if err := reshape.ReshapeContexts(ctx, spec); err != nil {
			return err
		}
	}
	if spec.Policy != current.Policy {
		if err := s.SetAnswerPolicy(spec.ID, spec.Policy); err != nil {
			return err
		}
	}
	if spec.RegistrationInterval != current.RegistrationInterval {
		interval := cmp.Or(keepAliveInterval(spec.RegistrationInterval), DefaultRegistrationInterval)
		if err := s.SetRegistrationInterval(spec.ID, interval); err != nil {
			return err
		}
	}
	spec.Topics = current.Topics
	s.mu.Lock()
	s.specs[spec.ID] = spec
	s.step.Carried++
	if s.preparing {
		s.work.progress.started()
	}
	s.mu.Unlock()
	s.work.ledger.PutSession(SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: SessionLive, ValidRow: true})
	return nil
}

func (s *workloadSessions) StopSession(ctx context.Context, id string) error {
	if err := s.workloadDriver.StopSession(ctx, id); err != nil {
		return err
	}
	s.mu.Lock()
	spec := s.specs[id]
	delete(s.specs, id)
	if s.preparing {
		s.work.progress.stopped()
	}
	s.mu.Unlock()
	s.work.ledger.PutSession(SessionRecord{SessionID: id, Topics: spec.Topics, State: SessionStopped, Retained: true, ValidRow: true})
	s.work.tracker.RecordSessionEnd(time.Now().UTC())
	return nil
}

// beginStep begins step, whose schedule is schedule, on the sessions the earlier steps left
// running: it stops each running session the schedule drops, at most knob drop_concurrency at a
// time (dropConcurrency), keeps those stops for the phase record (dropStops), and begins a new
// record period (ResetRecords), so the step's frames, registrations, stops and gap notices are its
// own; the step's schedule then starts the sessions it adds. It refuses a step that drops a held
// role whose holder it keeps, since only a stop hands a role back, so such a step would be measured
// with the role still held; and a step that drops a session that holds a role, since the
// workload's record of the roles (roles, and the ledger's) does not follow a stop's hand-back.
func (s *workloadSessions) beginStep(ctx context.Context, step string, schedule Schedule) error {
	concurrency, err := dropConcurrency(s.work.oc.Run.Run.Knobs, s.work.startConcurrency())
	if err != nil {
		return fmt.Errorf("load workload: knobs.drop_concurrency: %w", err)
	}
	ids := make(map[string]bool, len(schedule.Sessions))
	for _, session := range schedule.Sessions {
		ids[scheduleSessionID(session.ID)] = true
	}
	roles := make(map[string]bool, len(schedule.Roles))
	for _, role := range schedule.Roles {
		roles[scheduleRoleID(role.ID)] = true
	}
	s.mu.Lock()
	for _, role := range slices.Sorted(maps.Keys(s.roles)) {
		holder := s.roles[role]
		_, running := s.specs[holder]
		switch {
		case !roles[role]:
			s.mu.Unlock()
			return fmt.Errorf("load workload: %s drops role %s, which %s holds; only its holder's stop hands it back", step, role, holder)
		case running && !ids[holder]:
			s.mu.Unlock()
			return fmt.Errorf("load workload: %s drops session %s, which holds role %s; the workload's record of the role does not follow a stop's hand-back", step, holder, role)
		}
	}
	var dropped []string
	for id := range s.specs {
		if !ids[id] {
			dropped = append(dropped, id)
		}
	}
	s.step, s.preparing = stepSessions{Dropped: len(dropped)}, true
	s.startsBegan, s.startsEnded, s.startMS = time.Time{}, time.Time{}, nil
	s.work.progress.plan(0, len(dropped))
	if len(dropped) > 0 {
		at := time.Now().UTC()
		s.step.DropsStartedAt = &at
	}
	s.mu.Unlock()
	already := len(s.Stops())
	errs := make([]error, len(dropped), len(dropped)+1)
	next := make(chan int)
	var workers sync.WaitGroup
	for range min(concurrency, len(dropped)) {
		workers.Go(func() {
			for i := range next {
				errs[i] = s.StopSession(ctx, dropped[i])
			}
		})
	}
	for i := range dropped {
		if ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	workers.Wait()
	if len(dropped) > 0 {
		at := time.Now().UTC()
		s.mu.Lock()
		s.step.DropsEndedAt = &at
		s.mu.Unlock()
	}
	if err := errors.Join(append(errs, ctx.Err())...); err != nil {
		return err
	}
	dropStops := s.Stops()[already:]
	s.ResetRecords()
	s.mu.Lock()
	s.registrations, s.dropStops = 0, dropStops
	s.mu.Unlock()
	return nil
}

func isTransientListener503(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, ": 503 ") || strings.Contains(msg, "consumer_error") || strings.Contains(msg, "the message bus did not answer")
}

// retryTransientListener calls fn up to 6 times while it fails as a contended listener does
// (isTransientListener503), waiting 300 ms longer after each such failure than after the one
// before; a wait that ctx cuts short answers fn's last error.
func retryTransientListener(ctx context.Context, fn func() error) error {
	var err error
	for attempt := range 6 {
		err = fn()
		if err == nil || !isTransientListener503(err) {
			break
		}
		if workloadSleep(ctx, time.Duration(attempt+1)*300*time.Millisecond) != nil {
			return err
		}
	}
	return err
}

func (s *workloadSessions) FollowTopics(ctx context.Context, id string, topics []string) error {
	if err := retryTransientListener(ctx, func() error { return s.workloadDriver.FollowTopics(ctx, id, topics) }); err != nil {
		return err
	}
	s.mu.Lock()
	spec := s.specs[id]
	spec.Topics = slices.Clone(topics)
	s.specs[id] = spec
	s.mu.Unlock()
	s.work.ledger.PutSession(SessionRecord{SessionID: id, Topics: topics, State: SessionLive, ValidRow: true})
	return nil
}

func (s *workloadSessions) SendRole(ctx context.Context, from, role, text string) error {
	s.work.tracker.RecordRoleSend(time.Now().UTC())
	return s.workloadDriver.SendRole(ctx, from, role, text)
}

func (s *workloadSessions) MoveSession(ctx context.Context, id, listener string) error {
	if err := s.workloadDriver.MoveSession(ctx, id, listener); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.specs[id]
	spec.Listener = listener
	s.specs[id] = spec
	return nil
}

func (s *workloadSessions) SetAnswerPolicy(id string, policy AnswerPolicy) error {
	if err := s.workloadDriver.SetAnswerPolicy(id, policy); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.specs[id]
	spec.Policy = policy
	s.specs[id] = spec
	return nil
}

func (s *workloadSessions) recordRegistrations() []RegistrationTranscript {
	all := s.Registrations()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, registration := range all[s.registrations:] {
		if registration.KeepAlive {
			s.work.tracker.RecordKeepAlive(registration.At)
			continue
		}
		s.work.tracker.RecordRegistration(registration.At, len(registration.Topics))
	}
	s.registrations = len(all)
	return all
}

// spec is the running session id's spec.
func (s *workloadSessions) spec(id string) (SessionSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[id]
	return spec, ok
}

// absentSessions is the set of running sessions whose answer policy reads no frame
// (AnswerPolicy.Absent); on a native run, their contexts, <sid>/<ctx>, the recipients the native
// ledger names (nativeAbsent).
func (s *workloadSessions) absentSessions() map[string]bool {
	absent := map[string]bool{}
	s.mu.Lock()
	for id, spec := range s.specs {
		if spec.Policy.Absent {
			absent[id] = true
		}
	}
	s.mu.Unlock()
	if s.work.native != nil {
		return s.work.nativeAbsent(s, absent)
	}
	return absent
}

// eligibility is the run's own record of who may receive each stored message: the native ledger
// on a native run, and the recipient ledger on the listener.
func (w *loadWorkload) eligibility() eligibility {
	if w.native != nil {
		return w.native.ledger
	}
	return w.ledger
}

func (w *loadWorkload) liveReplicas() []ReplicaProcess {
	if w.native != nil {
		return w.nativeReplicas()
	}
	var replicas []ReplicaProcess
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program != programListener || program.Edge {
			continue
		}
		for _, generation := range program.Generations {
			child := w.children[generation.InstanceID]
			if child == nil {
				continue
			}
			select {
			case <-child.Done():
				continue
			default:
			}
			replicas = append(replicas, ReplicaProcess{MachineID: program.MachineID, InstanceID: generation.InstanceID,
				Address: generation.Address, InboxPrefix: generation.InboxPrefix})
		}
	}
	return replicas
}

type workloadReplicas struct {
	work     *loadWorkload
	sessions *workloadSessions
}

func (r workloadReplicas) StartReplacement(ctx context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	for _, program := range r.work.oc.Run.Run.Programs {
		if program.MachineID != old.MachineID {
			continue
		}
		for _, generation := range program.Generations {
			if generation.InstanceID == id {
				return r.work.startProgram(ctx, program, generation)
			}
		}
	}
	return ReplicaProcess{}, fmt.Errorf("load workload: no replacement generation %s", id)
}

func (r workloadReplicas) WaitReady(ctx context.Context, replica ReplicaProcess) error {
	return r.work.waitProgram(ctx, replica, programListener)
}

// SIGKILL kills replica: a native replica through its own container's supervisor, which answers
// once the program ended (endReplica), and any other as the attempt's child.
func (r workloadReplicas) SIGKILL(ctx context.Context, replica ReplicaProcess) error {
	if err := r.work.sampleProcesses(ctx); err != nil {
		return err
	}
	if r.work.native != nil {
		return r.work.endReplica(ctx, replica.InstanceID, "kill")
	}
	return r.work.children[replica.InstanceID].Signal(syscall.SIGKILL)
}

// SIGTERM ends replica as SIGKILL does, with its supervisor's term for a native one, which sends
// SIGKILL only once the program outlived its grace.
func (r workloadReplicas) SIGTERM(ctx context.Context, replica ReplicaProcess) error {
	if err := r.work.sampleProcesses(ctx); err != nil {
		return err
	}
	if r.work.native != nil {
		return r.work.endReplica(ctx, replica.InstanceID, "term")
	}
	return r.work.children[replica.InstanceID].Signal(syscall.SIGTERM)
}

func (r workloadReplicas) Wait(ctx context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
	if r.work.native != nil {
		return r.work.replicaWait(replica)
	}
	child := r.work.children[replica.InstanceID]
	if child == nil {
		return ReplicaWaitResult{}, errors.New("load workload: replica has no recorded process")
	}
	select {
	case <-ctx.Done():
		return ReplicaWaitResult{}, ctx.Err()
	case <-child.Done():
	}
	output := child.Output()
	result := ReplicaWaitResult{InstanceID: replica.InstanceID, StdoutEOF: output.Streams[0].EOF, StderrEOF: output.Streams[1].EOF}
	if output.WaitResult == nil {
		return result, errors.New("load workload: replica has no Wait result")
	}
	if output.WaitResult.ExitCode != nil {
		result.ExitCode = *output.WaitResult.ExitCode
	}
	if output.WaitResult.Signal != nil {
		result.Signal = *output.WaitResult.Signal
	}
	r.work.recordMu.Lock()
	for _, program := range r.work.programs {
		if program["instance_id"] == replica.InstanceID {
			program["ended_at"] = output.WaitResult.At
		}
	}
	r.work.recordMu.Unlock()
	return result, nil
}

// AssignedSessions is each of the run's sessions the harness assigned to replica, none where no
// step has started the run's sessions.
func (r workloadReplicas) AssignedSessions(_ context.Context, replica ReplicaProcess) ([]string, error) {
	ids := []string{}
	if r.sessions == nil {
		return ids, nil
	}
	r.sessions.mu.Lock()
	for id, spec := range r.sessions.specs {
		if spec.Listener == replica.InstanceID {
			ids = append(ids, id)
		}
	}
	r.sessions.mu.Unlock()
	slices.Sort(ids)
	return ids, nil
}

func (w *loadWorkload) call(ctx context.Context, method, address string, body any) ([]byte, int, error) {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	setWorkloadIdentity(req.Header, req.URL.Path, w.apiToken)
	response, err := w.opts.HTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err == nil && response.StatusCode/100 != 2 {
		err = fmt.Errorf("%s %s: HTTP %d", method, req.URL.Path, response.StatusCode)
	}
	return raw, response.StatusCode, err
}

func (w *loadWorkload) seedDispatch(ctx context.Context) error {
	if w.questionURL == "" {
		return nil
	}
	base, err := w.dispatchBase()
	if err != nil {
		return err
	}
	if _, _, err := w.call(ctx, http.MethodPost, base+"/api/v1/projects", map[string]any{"key": workloadProject, "name": "Load workload"}); err != nil {
		return err
	}
	raw, _, err := w.call(ctx, http.MethodPost, base+"/api/v1/issues", map[string]any{
		"project": workloadProject, "title": "Load workload question map", "force": true,
		"spec": "# Load workload\n\n:::ask{urgency=\"med\"}\nWhich delivery reached its recipient?\n:::\n",
	})
	if err != nil {
		return err
	}
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(raw, &issue); err != nil {
		return err
	}
	if issue.PrimaryArtifactID == "" {
		return errors.New("load workload: seed issue has no primary artifact")
	}
	w.questionURL += "?kind=artifact&id=" + url.QueryEscape(issue.PrimaryArtifactID)
	return w.emit(ctx, "dispatch_seed", map[string]string{"project": workloadProject, "artifact_id": issue.PrimaryArtifactID})
}

// dispatchBase is the scheme and host of Dispatch's question-map route (questionURL), which serve
// its API.
func (w *loadWorkload) dispatchBase() (string, error) {
	u, err := url.Parse(w.questionURL)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}

func (w *loadWorkload) webhook(ctx context.Context, client *listenerclient.Client, hook ProfileWebhook) error {
	at := time.Now().UTC()
	w.tracker.RecordWebhookDelivery(at, hook.Route, hook.Event)
	seq := w.readID.Add(1)
	id := fmt.Sprintf("load-%d", seq)
	raw, err := webhookPayload(hook, id, seq, at)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.URL+"/webhook/"+hook.Route, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header = w.webhookHeader(hook, id, raw, at)
	// The transport records each answer's status (answers.webhook.by_status): an HTTP error, such
	// as a 503 while NATS is contended, is a measured answer. Only a delivery with no answer fails.
	response, err := w.opts.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, response.Body)
	return err
}

// webhookPayload is the body of the delivery id of hook made at at: a GitHub event's, or a Slack
// event callback's. seq numbers the delivery's comment, run and check.
func webhookPayload(hook ProfileWebhook, id string, seq uint64, at time.Time) ([]byte, error) {
	payload := map[string]any{
		"action": "completed", "ref": "refs/heads/main", "after": strings.Repeat("a", 40),
		"repository":   map[string]any{"name": "load", "full_name": "example/load", "owner": map[string]string{"login": "example"}},
		"sender":       map[string]string{"login": "load-person", "type": "User"},
		"pull_request": map[string]any{"number": 1, "title": "Load workload", "html_url": "https://example.invalid/pull/1"},
		"number":       1, "comment": map[string]any{"id": seq, "body": "Load workload", "html_url": "https://example.invalid/comment/1"},
		"workflow_run": map[string]any{"id": seq, "name": "load", "status": "completed", "conclusion": "success", "head_branch": "main", "head_sha": strings.Repeat("a", 40)},
		"check_run":    map[string]any{"id": seq, "name": "load", "status": "completed", "conclusion": "success", "head_sha": strings.Repeat("a", 40)},
	}
	if hook.Route == "slack" {
		payload = map[string]any{"type": "event_callback", "event_id": id,
			"event": map[string]any{"type": "message", "channel": "load", "user": "load-person", "text": "Load workload", "ts": strconv.FormatInt(at.Unix(), 10) + ".000001"}}
	}
	return json.Marshal(payload)
}

// webhookHeader is the header of the delivery id of hook whose body is raw, signed at at with the
// run's own secret as GitHub or Slack signs a delivery.
func (w *loadWorkload) webhookHeader(hook ProfileWebhook, id string, raw []byte, at time.Time) http.Header {
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	if hook.Route == "slack" {
		timestamp, signature := SignSlackDelivery(w.webhookSecret, at, raw)
		header.Set("X-Slack-Request-Timestamp", timestamp)
		header.Set("X-Slack-Signature", signature)
		return header
	}
	header.Set("X-GitHub-Delivery", id)
	header.Set("X-GitHub-Event", hook.Event)
	header.Set("X-Hub-Signature-256", SignGitHubDelivery(w.webhookSecret, raw))
	return header
}

// replayLinesPerPart bounds replay and individual timing lines in an event part.
const replayLinesPerPart = 1000

// workloadReplay is the record's replay (R7, README "Results"): the corpus the run read back from
// its input folder, the stated and offered rates, and the answers of the deliveries it replayed.
type workloadReplay struct {
	Corpus        workloadReplayCorpus `json:"corpus"`
	RatePerS      float64              `json:"rate_per_s"`
	OfferedPerS   *float64             `json:"offered_per_s"`
	Sent          int                  `json:"sent"`
	Answers       AnswerSummary        `json:"answers"`
	ForeignSecret struct {
		Sent    int `json:"sent"`
		Refused int `json:"refused"`
	} `json:"foreign_secret"`
}

// workloadReplayCorpus names the replayed corpus by its manifest's name and source, the staged
// manifest's object, SHA-256 and generation, and its deliveries; FilesVerified holds once each
// staged file matched the manifest.
type workloadReplayCorpus struct {
	Name                     string `json:"name"`
	Source                   string `json:"source"`
	ManifestObject           string `json:"manifest_object"`
	ManifestSHA256           string `json:"manifest_sha256"`
	ManifestObjectGeneration string `json:"manifest_object_generation"`
	Deliveries               int    `json:"deliveries"`
	FilesVerified            bool   `json:"files_verified"`
}

// replayRate is the replay_rate_per_s of the run file's phase name, 0 where it replays nothing.
func (w *loadWorkload) replayRate(name string) float64 {
	for _, phase := range w.oc.Run.Run.Phases {
		if phase.Name == name && phase.ReplayRatePerS != nil {
			return *phase.ReplayRatePerS
		}
	}
	return 0
}

// readCorpus reads the run's staged corpus back into the working directory before any program
// starts, where a phase replays it (README "corpus"): manifest.json from the run's input folder,
// refused where its SHA-256 is not the run's, then each file it names in either corpus form
// (corpusManifestFiles), refused where one differs from the manifest.
func (w *loadWorkload) readCorpus(ctx context.Context) error {
	steps, rate := 0, 0.0
	for _, phase := range w.oc.Run.Phases {
		if r := w.replayRate(phase.Name); r > 0 {
			steps, rate = steps+len(phase.Profiles), r
		}
	}
	corpus := w.oc.Run.Run.Corpus
	switch {
	case steps == 0:
		return nil
	case steps > 1:
		return fmt.Errorf("load workload: %d steps replay the corpus, and the record holds one replay", steps)
	case corpus == nil:
		return errors.New("load workload: a phase replays, and the run names no corpus")
	}
	client, bucket := w.opts.CorpusClient, w.opts.CorpusBucket
	if client == nil {
		store, ok := w.oc.Recorder.Store.(GCSAttemptStore)
		if !ok {
			return errors.New("load workload: the corpus is staged in the results bucket, and the recorder writes to no bucket")
		}
		client, bucket = store.Client, store.Bucket
	}
	folder := w.oc.Run.Run.ResultsFolder
	if folder == "" {
		return errors.New("load workload: the corpus is staged under the run's results folder, and the run has none")
	}
	prefix := StageInputPrefix(folder, "corpus/"+corpus.Name)
	raw, object, err := client.GetBytes(ctx, bucket, prefix+"manifest.json", 0)
	if err != nil {
		return fmt.Errorf("load workload: corpus: %w", err)
	}
	if sum := sha256Hex(raw); sum != corpus.ManifestSHA256 {
		return fmt.Errorf("load workload: the staged %smanifest.json has SHA-256 %s, and the run names %s", prefix, sum, corpus.ManifestSHA256)
	}
	names, err := corpusManifestFiles(raw)
	if err != nil {
		return fmt.Errorf("load workload: %w", err)
	}
	dir := filepath.Join(w.oc.WorkDir, "corpus")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.WriteFile("manifest.json", raw, 0o644); err != nil {
		return err
	}
	for _, name := range names {
		if err := checkCorpusPath(name); err != nil {
			return fmt.Errorf("load workload: %w", err)
		}
		data, _, err := client.GetBytes(ctx, bucket, prefix+name, 0)
		if err != nil {
			return fmt.Errorf("load workload: corpus: %w", err)
		}
		local := filepath.FromSlash(name)
		if err := root.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(local, data, 0o644); err != nil {
			return err
		}
	}
	verified, _, err := LoadAndVerifyCorpus(dir)
	if err != nil {
		return fmt.Errorf("load workload: %w", err)
	}
	w.corpusDir = dir
	w.replay = &workloadReplay{
		Corpus: workloadReplayCorpus{Name: verified.Name, Source: verified.Source, ManifestObject: prefix + "manifest.json",
			ManifestSHA256: corpus.ManifestSHA256, ManifestObjectGeneration: strconv.FormatInt(object.Generation, 10),
			Deliveries: len(verified.Deliveries), FilesVerified: true},
		RatePerS: rate, Answers: AnswerSummary{ByStatus: map[string]int{}},
	}
	return nil
}

// replayConfig is a step's replay to the listener at base, at rate over window: each delivery
// signed with the run's webhook secret, but the knob foreign_secret's count, signed with another.
func (w *loadWorkload) replayConfig(base string, rate float64, window time.Duration) (ReplayConfig, error) {
	foreign, err := eventCount(w.oc.Run.Run.Knobs, "foreign_secret", 0)
	if err != nil {
		return ReplayConfig{}, fmt.Errorf("load workload: knobs: %w", err)
	}
	client := *w.opts.HTTP
	client.Transport = replayAnswerTransport{base: client.Transport}
	cfg := ReplayConfig{BaseURL: base, GitHubSecret: w.webhookSecret, SlackSecret: w.webhookSecret,
		RatePerSec: rate, Duration: window, Seed: w.oc.Run.Run.Seed, Client: &client}
	if foreign > 0 {
		// Any secret but the run's: the listener must refuse each such delivery with 401.
		cfg.ForeignSecret, cfg.ForeignSecretCount = rand.Text(), foreign
	}
	return cfg, nil
}

// recordReplay keeps the answers of the replayed deliveries: the record's replay, the step's
// offered webhook deliveries, and a webhook_delivery line of an event part for each (README
// "Event parts"). A delivery with no HTTP answer is a transport_error.
func (w *loadWorkload) recordReplay(ctx context.Context, result ReplayResult, window *answerWindow) error {
	r := w.replay
	r.Sent = result.Sent
	r.ForeignSecret.Sent, r.ForeignSecret.Refused = result.ForeignSecretSent, result.ForeignSecret401Count
	if result.Sent > 0 {
		offered := result.AchievedRatePerSec
		r.OfferedPerS = &offered
	}
	latencies := make([]float64, 0, len(result.Deliveries))
	lines := make([]json.RawMessage, 0, len(result.Deliveries))
	for i, delivery := range result.Deliveries {
		var status *int
		if delivery.Status != 0 {
			status = new(delivery.Status)
		}
		key, outcome := strconv.Itoa(delivery.Status), "accepted"
		switch {
		case delivery.Status == 0:
			key, outcome = "transport_error", "transport_error"
		case delivery.Status/100 != 2:
			outcome = "refused"
		}
		r.Answers.ByStatus[key]++
		latencies = append(latencies, delivery.LatencyMs)
		at := delivery.SentAt.UTC()
		observed := workloadAnswer{RequestID: w.answerID.Add(1), StartedAt: at,
			At: at.Add(time.Duration(delivery.LatencyMs * float64(time.Millisecond))), Kind: "webhook",
			Status: key, MS: delivery.LatencyMs, Phase: new(window.phase), Step: new(window.step),
			Route: new(delivery.Route), DeliveryID: new(delivery.DeliveryID)}
		observed.Window = window.label(observed)
		w.replayAnswerCount++
		if observed.Window == "steady" {
			w.replayAnswerSamples = append(w.replayAnswerSamples, observed.MS)
			if w.replayAnswerStatuses == nil {
				w.replayAnswerStatuses = map[string]int{}
			}
			w.replayAnswerStatuses[key]++
		}
		w.tracker.RecordWebhookDelivery(at, strings.TrimPrefix(delivery.Route, "/webhook/"), delivery.Event)
		value := struct {
			workloadAnswer
			Index         int    `json:"index"`
			Event         string `json:"event"`
			HTTPStatus    *int   `json:"status"`
			Outcome       string `json:"outcome"`
			ForeignSecret bool   `json:"foreign_secret"`
		}{observed, i, delivery.Event, status, outcome, delivery.ForeignSecret}
		line, err := json.Marshal(workloadEventLine{at, "webhook_delivery", value})
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	r.Answers.LatencySummary = latencySummary(latencies)
	w.partMu.Lock()
	defer w.partMu.Unlock()
	for part := range slices.Chunk(lines, replayLinesPerPart) {
		ref, err := w.writePart(ctx, part)
		if err != nil {
			return err
		}
		w.replayParts = append(w.replayParts, ref.Object)
	}
	return nil
}

func (w *loadWorkload) kvSequences(ctx context.Context) (map[string]uint64, error) {
	result := map[string]uint64{}
	for info := range w.legacy.StreamsInfo(nats.Context(ctx)) {
		if strings.HasPrefix(info.Config.Name, "KV_") {
			result[strings.TrimPrefix(info.Config.Name, "KV_")] = info.State.LastSeq
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// runStep runs step index of phase on its profile and schedule. last is whether it is the run's
// last step, whose settle the run keeps for its observers (DriverView.Settle).
func (w *loadWorkload) runStep(ctx context.Context, phase EffectivePhase, index int, profile ResolvedProfile, schedule Schedule, last bool) (stepErr error) {
	w.publishAcks, w.fetchTimes = w.publishAcks[:0], w.fetchTimes[:0]
	scope := answerScope{phase: phase.Name, step: index}
	ctx = context.WithValue(ctx, answerScopeKey{}, scope)
	// The step reports its progress from here to the end of its record, its schedule apart, which
	// its sampler reports (reportProgress).
	w.progress.begin(phase.Name, index, len(schedule.Sessions))
	defer w.reportProgress(ctx, w.opts.ProgressBound/progressReports)()
	if w.labels != nil {
		w.labels.begin(w.runningListeners())
	}
	replayRate := w.replayRate(phase.Name)
	if replayRate > 0 {
		// The corpus replays in place of the profile's webhook axis (README "replay_rate_per_s").
		schedule.Webhooks = nil
	}
	// warm is a native step's start from its phase's snapshot, nil for a step that starts none, and
	// build the snapshot a build's step builds, nil for any other step (README "Warm starts").
	var warm *WarmStartRecord
	var build *SnapshotBuild
	if w.native != nil {
		plan, planned, err := planNativeStep(schedule, profile, phaseRaise(phase, w.native.run.Setup.Partitions))
		if err != nil {
			return fmt.Errorf("load workload: phase %s step %d: %w", phase.Name, index, err)
		}
		schedule = planned
		w.native.mu.Lock()
		w.native.plan = plan
		w.native.mu.Unlock()
		phaseIndex := w.phaseIndex(phase)
		switch {
		case w.native.run.SnapshotBuild != "":
			if build, err = w.prepareBuild(ctx, phase, plan); err != nil {
				return err
			}
		case index == 0 && w.native.run.Warm[phaseIndex]:
			if warm, err = w.warmStart(ctx, phaseIndex, plan); err != nil {
				return err
			}
		}
	}
	// The run's first step makes the session driver, and each later step carries its sessions: it
	// stops the sessions its schedule drops (beginStep), starts those it adds, and the run's end
	// abandons them (abandonSessions).
	if w.sessions == nil {
		plugins, err := sessionPlugins(w.oc.Run.Run.Knobs[sessionPluginsKnob])
		if err != nil {
			return fmt.Errorf("load workload: knobs.%s: %w", sessionPluginsKnob, err)
		}
		var driver workloadDriver
		if w.native != nil {
			native, err := w.newNativeDriver(schedule.Seed)
			if err != nil {
				return err
			}
			driver = native
		} else {
			listeners := map[string]*listenerclient.Client{}
			for _, replica := range w.liveReplicas() {
				listeners[replica.InstanceID] = w.clients[replica.InstanceID]
			}
			listener, err := NewListenerSessions(ListenerSessionsConfig{
				Connect: w.connectSession, Listeners: listeners, Seed: schedule.Seed, RecordArrivals: w.driver().observed(), observed: w.driver().observed(),
			})
			if err != nil {
				return err
			}
			driver = listener
		}
		w.recordMu.Lock()
		w.sessions = &workloadSessions{workloadDriver: driver, work: w, plugins: plugins, specs: map[string]SessionSpec{}, roles: map[string]string{}}
		w.recordMu.Unlock()
	}
	sessions := w.sessions
	eventContext := &EventContext{Sessions: sessions, Replicas: w.liveReplicas(), SettleBound: w.oc.Run.Settle,
		ObserverServer: w.oc.Run.Run.ObserverServer, ReplicaController: workloadReplicas{work: w, sessions: sessions},
		NATSController: w.opts.NATSController, BracketHooks: slices.Clone(w.opts.EventBracketHooks)}
	if w.native != nil {
		eventContext.Native = &nativeEventContext{work: w, sessions: sessions, stepCtx: ctx, endSchedule: func() {}}
	}
	// A run that names no probe leaves the interface nil, never a nil *workloadProbe in it.
	if w.probeControl != nil {
		eventContext.Probe = w.probeControl
	}
	w.lastEvent = eventContext
	if eventContext.NATSController == nil {
		eventContext.NATSController = workloadNodes{w}
	}
	eventContext.Faults = w.faultContext(sessions, eventContext)
	// nojs_requests takes its share of the calls the step has made since its schedule began.
	var noJSFrom uint64
	var noJSSince time.Time
	if w.audit != nil && w.oc.Run.Run.Audit.NoJS {
		eventContext.SendNoJSRequests = func(ctx context.Context, share float64) (NoJSRequests, error) {
			return w.sendNoJSRequests(ctx, share, noJSSince, noJSFrom, schedule.Duration)
		}
	}
	eventContext.RevokeCredential = func(ctx context.Context, id string) ([]EventEvidence, error) {
		w.broker.Revoke(id)
		next, err := RevokeUser(w.auth, "session-"+id)
		if err != nil {
			return nil, err
		}
		if err := w.applyAuth(ctx, next); err != nil {
			return nil, err
		}
		return []EventEvidence{{Kind: "credential_revoked", At: time.Now().UTC(), Detail: id}}, nil
	}
	eventContext.StoreMessages = func(ctx context.Context, ids []string, count int) ([]MovedMessage, error) {
		result := make([]MovedMessage, 0, count)
		for i := range count {
			id := ids[i%len(ids)]
			spec, _ := sessions.spec(id)
			fence, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return result, err
			}
			if err := w.tracker.DrainTo(ctx, fence.State.LastSeq); err != nil {
				return result, err
			}
			before := fence.State.LastSeq
			if err := w.clients[spec.Listener].Send(ctx, listenerwire.SendRequest{
				MessageBody: listenerwire.MessageBody{Source: "agent", Message: "load post-move delivery"}, TargetSession: id,
			}); err != nil {
				return result, err
			}
			info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return result, err
			}
			if err := w.tracker.DrainTo(ctx, info.State.LastSeq); err != nil {
				return result, err
			}
			found := false
			for _, message := range w.tracker.StoredAfter(before) {
				if strings.HasSuffix(message.Subject, ".agent."+id) {
					result = append(result, MovedMessage{SessionID: id, Stored: message})
					found = true
					break
				}
			}
			if !found {
				return result, errors.New("load workload: post-move send has no independently observed stored copy")
			}
		}
		return result, nil
	}
	// The stops of the sessions the step drops lie before its window, which counts only its own load.
	if err := sessions.beginStep(ctx, fmt.Sprintf("phase %s step %d", phase.Name, index), schedule); err != nil {
		return err
	}
	if w.native != nil {
		if err := w.startAbsent(ctx, sessions, w.native.plan); err != nil {
			return err
		}
	}
	// The step prepares first: its sessions start and its roles bind. Its window is its schedule's
	// (README "ramp" and "duration"): it starts when the schedule's clock starts, its steady window
	// at the ramp's end, and it ends with the schedule, before the settle, so neither the
	// preparation nor the settle dilutes the offered load it measures.
	prepared := time.Now().UTC()
	started, rampEnd, ended := prepared, prepared.Add(phase.Ramp), time.Time{}
	scheduleStarted := make(chan struct{})
	firstSeq := w.tracker.LastObservedSeq()
	// The key-value writes are counted again from the clock's start (BeforeClock), so the rates
	// hold none of the preparation's; this first read stands where the clock never starts.
	beforeKV, err := w.kvSequences(ctx)
	if err != nil {
		return err
	}
	var records []EventRecord
	// apiTally counts a native step's JetStream API requests from its ramp's end to its end
	// (PhaseAPIRequests), nil until the schedule's clock starts.
	var apiTally *traceTally
	var offered *offeredLoop
	busiest := 0
	if w.native != nil {
		ats := make([]time.Duration, len(schedule.Messages))
		for i, message := range schedule.Messages {
			ats[i] = message.At
		}
		busiest = busiestSecond(ats)
		offered = newOfferedLoop(offeredBound(busiest))
		w.native.mu.Lock()
		w.native.offeredBusiest = busiest
		w.native.mu.Unlock()
	}
	// registrationLoop is the open loop the step's schedule issues its registrations through, nil
	// where it schedules none.
	var registrationLoop *offeredLoop
	busiestRegistrations := 0
	if len(schedule.Registrations) > 0 {
		ats := make([]time.Duration, len(schedule.Registrations))
		for i, registration := range schedule.Registrations {
			ats[i] = registration.At
		}
		busiestRegistrations = busiestSecond(ats)
		registrationLoop = newOfferedLoop(offeredBound(busiestRegistrations))
	}
	// caughtUp is a native step's wait for fan-out before its clock, nil until it began.
	var caughtUp *CatchUpRecord
	// kvFrom is when the step's key-value writes count from, the clock's start, nil until then
	// (BeforeClock).
	var kvFrom *time.Time
	// The phase's planted fault runs over its first step (README.md, "The event catalogue"): armed
	// before the schedule's clock starts, in effect through the load and the settle, and removed
	// after the comparison cut. Its removal is deferred before the accounting, so it runs after
	// the accounting's own removal on every path, and does nothing once that one ran.
	var fault plantedFault
	if phase.Fault != nil && index == 0 {
		if fault, err = startPlantedFault(eventContext, *phase.Fault); err != nil {
			return fmt.Errorf("load workload: %w", err)
		}
		defer func() { stepErr = errors.Join(stepErr, fault.disarm()) }()
	}
	// settled is when the deliveries settled after the schedule, zero until they have.
	var settled time.Time
	// fill is the step's fill_mailboxes event once its drain ended (takeFill), and fillErr its
	// drain's and its guard's error, which fail the step.
	var fill *nativeFill
	var fillErr error
	// marginDrain is the drain after the last rung of a margin phase's ladder, which this step
	// climbed, nil on every other step.
	var marginDrain *FullStoreDrain
	// sample records the registrations so far and a gauge sample, reads the consumers (previous is
	// sampleConsumers') and samples the processes. It answers the start of its consumer read.
	sample := func(ctx context.Context, previous time.Time) (time.Time, error) {
		sessions.recordRegistrations()
		sessions.mu.Lock()
		live, held := len(sessions.specs), len(sessions.roles)
		if w.native != nil {
			live -= len(w.native.plan.absent)
		}
		sessions.mu.Unlock()
		w.tracker.RecordGaugeSample(time.Now().UTC(), live, held)
		if w.native != nil {
			w.recordNativeGauge(sessions)
		}
		start, err := w.sampleConsumers(ctx, previous)
		if err != nil {
			return start, err
		}
		return start, w.sampleProcesses(ctx)
	}
	// The sampler samples over the schedule's span on a goroutine of its own, so that no read
	// delays an action of the schedule: at once when the schedule's clock starts, then at each tick
	// of SampleInterval. An error of a sample ends the schedule (running), and the step returns it.
	running, endSchedule := context.WithCancel(ctx)
	defer endSchedule()
	stopSampler := make(chan struct{})
	var sampler sync.WaitGroup
	var samplerErr error
	runSampler := func() {
		ticker := time.NewTicker(w.opts.SampleInterval)
		defer ticker.Stop()
		var previous time.Time
		for {
			var err error
			if previous, err = sample(running, previous); err != nil {
				samplerErr = err
				endSchedule()
				return
			}
			select {
			case <-stopSampler:
				return
			case <-running.Done():
				return
			case <-ticker.C:
			}
		}
	}
	// Once the schedule's initial sessions have started, each one's assigned listener is copied into
	// the events' session specs. Only the schedule's goroutine changes those specs, so the copy
	// runs there, in Sleep.
	assignmentsSynced := false
	syncAssignments := func() {
		if assignmentsSynced || len(eventContext.SessionSpecs) < len(schedule.Sessions) {
			return
		}
		sessions.mu.Lock()
		for i, spec := range eventContext.SessionSpecs {
			if current, ok := sessions.specs[spec.ID]; ok {
				eventContext.SessionSpecs[i] = current
			}
		}
		sessions.mu.Unlock()
		assignmentsSynced = true
	}
	eventContext.Sleep = func(ctx context.Context, duration time.Duration) error {
		syncAssignments()
		return workloadSleep(ctx, duration)
	}
	defer func() {
		w.progress.to(stageRecording)
		if ended.IsZero() {
			ended = time.Now().UTC()
		}
		if w.native != nil {
			// The windows' bounds are the schedule's only once its clock started.
			select {
			case <-scheduleStarted:
				w.recordContainerWindows(phase.Name, index, rampEnd, ended)
			default:
			}
		}
		if w.native != nil && fill == nil {
			// A step that failed before its end took its fill_mailboxes event ends the event's drain,
			// whose raise still goes out, and keeps what the event read.
			endSchedule()
			if fill, _ = w.takeFill(context.WithoutCancel(ctx)); fill != nil {
				fillErr = errors.Join(fillErr, fill.err)
			}
		}
		registrations := sessions.recordRegistrations()
		// count_at_send reads each listener's /metrics after its window before the transcripts are
		// cut, so the after count covers every receipt the cut holds.
		var cut faultCut
		if fault != nil && phase.Fault.Name == "count_at_send" {
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			if read := eventContext.Faults.ReadListenerMetrics; read != nil {
				cut.AfterMetrics, cut.AfterMetricsErr = read(readCtx, "after")
			} else {
				cut.AfterMetricsErr = errors.New("count_at_send: no /metrics read")
			}
			readCancel()
		}
		frames := sessions.Transcripts()
		comparisonCut := time.Now().UTC()
		if fill != nil && w.native.trace != nil {
			w.native.trace.excuseRoomRefusals(prepared, comparisonCut)
		}
		stored := []StoredMessage{}
		var window windowEligible
		var bytesRead uint64
		for _, message := range w.tracker.StoredAfter(firstSeq) {
			if message.StoredAt.Before(rampEnd) || !message.StoredAt.Before(ended) {
				continue
			}
			stored = append(stored, message)
			bytesRead += uint64(message.Bytes)
			result := w.eligibility().EligibleRecipients(message)
			w.tracker.RecordEligibleRecipients(message.StreamSeq, result.ByKind)
			window.add(message, result)
		}
		absent := sessions.absentSessions()
		accounting := DeliveryAccounting{Registrations: registrations}
		if fill != nil && fill.store.record.Drain != nil {
			drain, partitions := *fill.store.record.Drain, w.native.run.Setup.Partitions
			accounting.Owed = func(l LostDelivery) bool { return drain.owes(l, partitions) }
		}
		if marginDrain != nil {
			drain, partitions := *marginDrain, w.native.run.Setup.Partitions
			accounting.Owed = func(l LostDelivery) bool { return drain.owes(l, partitions) }
		}
		var counts StorageToReceiptSummary
		lost := []LostDelivery{}
		var lostCopies *LostCopies
		if w.native != nil {
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), nativeLostReadBound)
			var copies LostCopies
			counts, lost, copies = w.countNativeDeliveries(readCtx, accounting, stored, frames, absent)
			readCancel()
			lostCopies = &copies
			w.progress.polled()
		} else {
			accounting.OnLost = func(l LostDelivery) { lost = append(lost, l) }
			counts = accounting.CountStorageToReceipt(stored, w.eligibility(), frames, absent)
		}
		if fault != nil {
			// The window's boundaries are the schedule's only once its clock started.
			select {
			case <-scheduleStarted:
				cut.MeasuredFrom, cut.WorkloadStoppedAt = rampEnd, ended
			default:
			}
			cut.Frames, cut.Registrations, cut.Counts, cut.Lost, cut.Absent, cut.SettledAt, cut.ComparisonCutAt = frames, registrations, counts, lost, absent, settled, comparisonCut
			faultCtx, faultCancel := context.WithTimeout(context.WithoutCancel(ctx), faultFinalizeBound)
			stepErr = errors.Join(stepErr, fault.finalize(faultCtx, cut), fault.disarm())
			faultCancel()
			records = append(records, fault.record())
		}
		kvRates := map[string]float64{}
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		afterKV, kvErr := w.kvSequences(endCtx)
		cancel()
		if kvErr != nil {
			stepErr = errors.Join(stepErr, kvErr)
		}
		for bucket, after := range afterKV {
			before := beforeKV[bucket]
			rate, rateErr := KVWriteRate(before, after, ended.Sub(started))
			if rateErr != nil {
				stepErr = errors.Join(stepErr, rateErr)
				continue
			}
			kvRates[bucket] = rate
		}
		var fanoutStreamReads map[string]FanoutStreamRead
		if w.native != nil {
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			fanoutStreamReads = readFanoutStreams(readCtx, w.native.storeConnection)
			readCancel()
		}
		profileAxes := map[string]float64{}
		var profileSteps any
		for _, source := range w.oc.Run.Run.Phases {
			if source.Name != phase.Name {
				continue
			}
			maps.Copy(profileAxes, source.Axes)
			if len(source.Steps) > 0 {
				profileSteps = source.Steps
			}
			break
		}
		var faultName any
		if phase.Fault != nil {
			faultName = phase.Fault.Name
		}
		var replayRatePerS any
		if replayRate > 0 {
			replayRatePerS = replayRate
		}
		sessions.mu.Lock()
		live, held, cameBy := len(sessions.specs), len(sessions.roles), sessions.step
		stops := append([]StopTranscript{}, sessions.dropStops...)
		sessions.mu.Unlock()
		stops = append(stops, sessions.Stops()...)
		start := sessions.sessionStart(w.startConcurrency())
		start.CatchUp = caughtUp
		if ended.After(rampEnd) {
			w.tracker.RecordGaugeSample(ended.Add(-time.Nanosecond), live, held)
		}
		margin := w.marginOf(phase)
		var spans []answerSpan
		if margin != nil {
			// A step that failed before its ladder stopped ends the climb first.
			margin.stop()
			<-margin.done
			spans = margin.ladder.publishSpans()
		}
		answerCtx, answerCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		answers, answerParts, answerErr := w.writeAnswers(answerCtx, &answerWindow{scope, started, rampEnd, ended}, spans...)
		answerCancel()
		stepErr = errors.Join(stepErr, answerErr)
		eventCtx, eventCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		for i := range records {
			if fill != nil && records[i].Name == fillMailboxes {
				setFullStoreFields(&records[i], fill.store.record)
				markFailed(&records[i], fillErr)
			}
			completeKillTimings(&records[i], frames, ended)
			stepErr = errors.Join(stepErr, w.writeEventRecord(eventCtx, &records[i], index))
		}
		stepErr = errors.Join(stepErr, fillErr)
		eventCancel()
		byKind := RegisteredEventMakers()
		eventNames := []string{}
		for _, record := range records {
			eventNames = append(eventNames, record.Name)
		}
		var settledAt *time.Time
		if !settled.IsZero() {
			settledAt = &settled
		}
		var storedKinds *StoredKinds
		var copyLag *LatencySummary
		var hot *HotRecipient
		var apiRequests *PhaseAPIRequests
		var copyAcks *PhaseCopyAcks
		var offeredLoad, registrationLoad *OfferedLoad
		if offered != nil {
			load := offered.record(busiest, rampEnd, ended)
			offeredLoad = &load
		}
		if registrationLoop != nil {
			load := registrationLoop.record(busiestRegistrations, rampEnd, ended)
			registrationLoad = &load
		}
		if w.native != nil {
			sources := map[uint64]time.Time{}
			for _, message := range stored {
				sources[message.StreamSeq] = message.StoredAt
			}
			var lags copyLags
			storedKinds, lags = w.native.readKinds(context.WithoutCancel(ctx), fill, started, sources)
			w.progress.polled()
			copyLag = new(lags.summary())
			hot = readHotRecipient(stored, w.native.ledger, ended.Sub(rampEnd).Seconds(), lags, frames, absent)
		}
		if warm != nil {
			select {
			case <-scheduleStarted:
				w.recordMu.Lock()
				stepErr = errors.Join(stepErr, w.finishWarmStart(warm, storedKinds, warm.StoredKinds, w.tracker.StoredAfter(firstSeq), frames, absent, started))
				w.recordMu.Unlock()
			default:
			}
		}
		if apiTally != nil {
			w.native.trace.cutTally(apiTally, ended)
			drainCtx, drainCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			stepErr = errors.Join(stepErr, w.drainRequests(drainCtx, w.startedReplicas(), false))
			drainCancel()
			requests := w.native.trace.closeTally(apiTally)
			apiRequests = &requests
			acks := w.native.trace.copyAcks(apiTally)
			acks.Layout = w.native.run.Setup.Layout
			copyAcks = &acks
		}
		if margin != nil {
			finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), storedKindsReadBound)
			stepErr = errors.Join(stepErr, w.finishMargin(finishCtx, margin, counts, frames, absent, index))
			finishCancel()
		}
		phaseRecord := map[string]any{
			"name": phase.Name, "profile": map[string]any{"version": profile.Version, "provisional": profile.Provisional,
				"scale": profile.Scale, "steps": profileSteps, "axes": profileAxes, "seed": schedule.Seed},
			"prepared_at": prepared, "started_at": started, "ramp_end_at": rampEnd, "ended_at": ended, "replay_rate_per_s": replayRatePerS,
			"sessions": cameBy, "session_start": start,
			"offered": w.phaseOffered(rampEnd, ended, window), "counts": counts,
			"lost_deliveries": lost, "lost_copies": lostCopies, "decision_trace": w.decisionTraceRecord(phase.Name),
			"settled_at": settledAt, "comparison_cut_at": comparisonCut,
			"answers": answers, "request_answers": answerParts, "step": index, "kv_writes_per_s": kvRates, "kv_writes_from": kvFrom,
			"stream_bytes_read": bytesRead, "stream_bytes_per_delivered": StreamBytesPerDeliveredMessage(bytesRead, counts.Delivered), "fanout_streams": fanoutStreamReads,
			"stored_kinds": storedKinds, "copy_lag": copyLag, "hot_recipient": hot, "jetstream_api_requests": apiRequests, "copy_acks": copyAcks, "offered_load": offeredLoad, "registration_load": registrationLoad, "events": eventNames, "fault": faultName, "session_stops": stops,
			"registration_transcripts": registrations, "recipient_transcripts": frames,
		}
		if warm != nil {
			phaseRecord["warm_start"] = warm
		}
		if w.labels != nil {
			phaseRecord["offered_labels"] = w.labels.take()
		}
		w.recordMu.Lock()
		for _, record := range records {
			destination := w.events
			switch byKind[record.Name] {
			case "fault":
				destination = w.faults
			case "drive":
				destination = w.drives
			}
			destination[record.Name] = append(destination[record.Name], record)
		}
		w.phases = append(w.phases, phaseRecord)
		w.recordMu.Unlock()
	}()
	options := ScheduleRunOptions{Events: eventContext, StartConcurrency: w.startConcurrency(), Registrations: registrationLoop}
	options.ScheduleStarted = func(at time.Time) {
		started, rampEnd = at, at.Add(phase.Ramp)
		if w.native != nil {
			eventContext.Native.rampEnd = rampEnd
		}
		if w.native != nil && w.native.trace != nil {
			apiTally = w.native.trace.tally(rampEnd)
		}
		sessions.mu.Lock()
		sessions.preparing = false
		sessions.mu.Unlock()
		w.progress.to(stageSchedule)
		close(scheduleStarted)
		sampler.Go(runSampler)
	}
	// A native step's clock waits for fan-out to take every registration its starts wrote
	// (waitCatchUp), and a step still behind at the bound fails before its clock. A warm step's
	// start already caught up (checkCleanStart), and a snapshot's build waits until its deadline's
	// tail and then builds the snapshot in place of its clock. The step's key-value writes then
	// count from here, and a planted fault is armed last.
	options.BeforeClock = func(ctx context.Context) error {
		switch {
		case warm != nil:
			caughtUp = warm.CleanStart.CatchUp
		case w.native != nil:
			bound := catchUpBound
			if build != nil {
				bound = buildCatchUpBound(ctx)
			}
			record, err := w.waitCatchUp(ctx, bound)
			caughtUp = &record
			if err != nil {
				if build != nil {
					err = w.failBuild(build, err)
				}
				return fmt.Errorf("load workload: phase %s step %d: %w", phase.Name, index, err)
			}
			if build != nil {
				return w.buildSnapshot(ctx, build, sessions, record)
			}
		}
		var err error
		if beforeKV, err = w.kvSequences(ctx); err != nil {
			return err
		}
		kvFrom = new(time.Now().UTC())
		if fault != nil {
			return fault.arm(ctx)
		}
		return nil
	}
	if fault != nil {
		// A store fault is planted from the measured window's start, its later steps at their
		// offsets after it; another fault answers no act.
		options.Acts = fault.acts(phase.Ramp)
	}
	firstClient := func() (*listenerclient.Client, error) {
		for _, replica := range eventContext.liveReplicas() {
			if client := w.clients[replica.InstanceID]; client != nil {
				return client, nil
			}
		}
		return nil, errors.New("load workload: no live listener")
	}
	options.BindRole = func(ctx context.Context, role, id string) error { return w.bindRole(ctx, sessions, role, id) }
	options.Webhook = func(ctx context.Context, hook ProfileWebhook) error {
		client, err := firstClient()
		if err != nil {
			return err
		}
		return w.webhook(ctx, client, hook)
	}
	options.QuestionMap = func(ctx context.Context) error {
		if w.questionURL == "" {
			if w.beforeCounters[programDispatch] {
				return nil
			}
			return errors.New("load workload: no served question-map route")
		}
		w.tracker.RecordQuestionMap(time.Now().UTC())
		_, _, err := w.call(ctx, http.MethodGet, w.questionURL, nil)
		return err
	}
	services := map[int]*nats.Subscription{}
	defer func() {
		for _, subscription := range services {
			stepErr = errors.Join(stepErr, subscription.Unsubscribe())
		}
	}()
	for _, message := range schedule.Messages {
		for _, group := range message.Recipients {
			if group.Kind != "service_durable" {
				continue
			}
			for _, recipient := range group.IDs {
				if services[recipient] != nil {
					continue
				}
				name := fmt.Sprintf("load-service-%d", recipient)
				if _, err := w.legacy.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx)); err != nil {
					return err
				}
				subscription, err := w.legacy.PullSubscribe("", name, nats.Bind(bus.Stream, name))
				if err != nil {
					return err
				}
				services[recipient] = subscription
				w.ledger.PutServiceDurable(ServiceDurableRecord{Name: name, FilterSubjects: []string{"notifications.>"}, Active: true})
			}
		}
	}
	options.Message = func(ctx context.Context, message ProfileMessage) error {
		if w.native != nil {
			return w.offerNativeMessage(ctx, offered, started.Add(message.At), message)
		}
		client, err := firstClient()
		if err != nil {
			return err
		}
		// Each generated family has a real stream publish. Targeted sends and
		// role forwards are additional stored copies, measured as such by the
		// independent observer rather than mistaken for the target profile.
		id := fmt.Sprintf("load-%d", w.readID.Add(1))
		subject := "notifications." + message.Family + ".load." + id
		switch message.Family {
		case "envoy_kept":
			subject = bus.KeptTopicPrefix + "load." + id
		case "agent":
			subject = "notifications.agent.load-" + id
		case "other":
			subject = "notifications.load.other." + id
		}
		envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id,
			Topic: subject, DedupeKey: id, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "Load workload"}
		if err := w.publishOffered(ctx, subject, envelope); err != nil {
			return err
		}
		for _, group := range message.Recipients {
			for _, recipient := range group.IDs {
				switch group.Kind {
				case "session", "direct", "agent":
					err = client.Send(ctx, listenerwire.SendRequest{MessageBody: listenerwire.MessageBody{Source: "agent", Message: "Load workload"}, TargetSession: scheduleSessionID(recipient)})
				case "role", "role_holder":
					w.tracker.RecordRoleSend(time.Now().UTC())
					err = client.Publish(ctx, listenerwire.PublishRequest{MessageBody: listenerwire.MessageBody{Source: "agent", Message: "Load workload"}, Topic: "notifications.role." + scheduleRoleID(recipient)})
				case "topic":
					err = client.Publish(ctx, listenerwire.PublishRequest{MessageBody: listenerwire.MessageBody{Source: "agent", Message: "Load workload"}, Topic: fmt.Sprintf("notifications.load.topic.%d", recipient)})
				case "service_durable":
					fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					fetchAt := time.Now()
					messages, fetchErr := services[recipient].Fetch(1, nats.Context(fetchCtx))
					w.fetchTimes = append(w.fetchTimes, time.Since(fetchAt))
					cancel()
					for _, received := range messages {
						err = errors.Join(err, received.Ack())
					}
					if fetchErr != nil && !(errors.Is(fetchErr, context.DeadlineExceeded) && ctx.Err() == nil) {
						err = errors.Join(err, fetchErr)
					}
				default:
					err = fmt.Errorf("load workload: unsupported recipient kind %s", group.Kind)
				}
				if err != nil {
					return fmt.Errorf("load workload: message %s/%s: %w", message.Family, group.Kind, err)
				}
			}
		}
		return nil
	}
	var events []ScheduledEvent
	offset := time.Duration(index) * (phase.Ramp + phase.StepDuration)
	for _, event := range phase.Events {
		if event.At < offset || event.At >= offset+schedule.Duration {
			continue
		}
		event.At -= offset
		if _, ok := LookupEventMaker(event.Name); !ok {
			return fmt.Errorf("load workload: no event maker %s", event.Name)
		}
		events = append(events, event)
	}
	scheduleCtx := running
	if stepHasDrive(events) {
		hooks := w.opts.DriveHooks
		if hooks == nil {
			hooks = w.driveHooks(eventContext, sessions, schedule, options.BindRole)
		}
		scheduleCtx = WithDriveHooks(running, hooks)
	}
	// A margin step's schedule runs until its ladder stops, which ends it before its duration.
	if phase.Margin != nil && eventContext.Native != nil {
		var endLadder context.CancelFunc
		scheduleCtx, endLadder = context.WithCancel(scheduleCtx)
		defer endLadder()
		eventContext.Native.endSchedule = endLadder
	}
	syncAssignments()
	if _, err := sample(ctx, time.Time{}); err != nil {
		return err
	}
	if eventContext.SendNoJSRequests != nil {
		if noJSFrom, err = w.auditAPITotal(ctx); err != nil {
			return err
		}
		noJSSince = time.Now()
	}
	// A phase with replay_rate_per_s replays the corpus beside the schedule, over the step's steady
	// window after its ramp.
	type replayDone struct {
		result ReplayResult
		err    error
	}
	var replayed chan replayDone
	replayCtx, stopReplay := context.WithCancel(ctx)
	defer stopReplay()
	if replayRate > 0 {
		client, err := firstClient()
		if err != nil {
			return err
		}
		window := schedule.Duration - phase.Ramp
		if w.replay == nil || window <= 0 {
			return fmt.Errorf("load workload: phase %s replays with no corpus read or no steady window", phase.Name)
		}
		cfg, err := w.replayConfig(client.URL, replayRate, window)
		if err != nil {
			return err
		}
		replayed = make(chan replayDone, 1)
		go func() {
			// The replay starts at the ramp's end of the schedule's clock, as the profile's own
			// operations do.
			select {
			case <-scheduleStarted:
			case <-replayCtx.Done():
				replayed <- replayDone{err: replayCtx.Err()}
				return
			}
			if err := workloadSleep(replayCtx, phase.Ramp); err != nil {
				replayed <- replayDone{err: err}
				return
			}
			result, err := ReplayCorpus(replayCtx, w.corpusDir, cfg)
			replayed <- replayDone{result, err}
		}()
	}
	records, err = RunScheduleOnSessions(scheduleCtx, schedule, sessions, events, options)
	if errors.Is(err, errSnapshotBuilt) {
		ended = time.Now().UTC()
		close(stopSampler)
		return nil
	}
	w.progress.to(stageSettling)
	if margin := w.marginOf(phase); margin != nil {
		if err != nil && !errors.Is(err, context.Canceled) {
			margin.stop()
		}
		select {
		case <-margin.done:
		case <-ctx.Done():
		}
		// The ladder's stop cancels the schedule it outlasts; that is its end, not the step's failure.
		if margin.ladder.record.Stop != nil && errors.Is(err, context.Canceled) && ctx.Err() == nil {
			err = nil
		}
		err = errors.Join(err, margin.err)
	}
	ended = time.Now().UTC()
	if offered != nil {
		err = errors.Join(err, offered.wait())
	}
	if registrationLoop != nil {
		err = errors.Join(err, registrationLoop.wait())
	}
	if apiTally != nil {
		// A take between ended and this cut can count a request read after ended: at most the
		// requests of those microseconds, against a window of minutes.
		w.native.trace.cutTally(apiTally, ended)
	}
	close(stopSampler)
	sampler.Wait()
	if samplerErr != nil {
		err = errors.Join(fmt.Errorf("load workload: sampler: %w", samplerErr), err)
	}
	if replayed != nil {
		if err != nil {
			stopReplay()
		}
		done := <-replayed
		replayRecordCtx, replayRecordCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err = errors.Join(err, done.err, w.recordReplay(replayRecordCtx, done.result, &answerWindow{scope, started, rampEnd, ended}))
		replayRecordCancel()
	}
	if err != nil {
		return err
	}
	settleUntil := time.Now().Add(w.oc.Run.Settle)
	if w.native != nil {
		// The full-store phase's drain may outlast its schedule; its settle runs until the later of
		// the drain's end and the settle bound after the phase's end.
		fill, fillErr = w.takeFill(ctx)
		if fill != nil && fill.store.record.Drain != nil {
			settleUntil = fullStoreSettleUntil(*fill.store.record.Drain, ended, w.oc.Run.Settle)
		}
	}
	info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	if err := w.tracker.DrainTo(ctx, info.State.LastSeq); err != nil {
		return err
	}
	// The ladder's last rung settles as the full-store phase does, until its drain ends.
	if margin := w.marginOf(phase); margin != nil {
		drain, err := margin.ladder.drain(ctx, w.progressSleep)
		if err != nil {
			return err
		}
		marginDrain = &drain
		settleUntil = fullStoreSettleUntil(drain, ended, w.oc.Run.Settle)
	}
	if err := w.settleDeliveries(ctx, sessions, firstSeq, settleUntil); err != nil {
		return err
	}
	settled = time.Now().UTC()
	if fill != nil && fillErr == nil {
		fillErr = w.finishFill(ctx, fill, started)
	}
	// The last step's settle as the run's observers read it (DriverView.Settle).
	var settle DriverSettle
	if last && w.driver().observed() {
		settle = DriverSettle{Phase: phase.Name, Step: index, ProducersStoppedAt: ended, Fence: info.State.LastSeq, SettledAt: settled,
			Outstanding: []LostDelivery{}, Absent: []string{}}
		absent := sessions.absentSessions()
		settle.LiveWork = (DeliveryAccounting{OnLost: func(lost LostDelivery) { settle.Outstanding = append(settle.Outstanding, lost) }}).
			CountStorageToReceipt(w.tracker.StoredAfter(firstSeq), w.eligibility(), sessions.Transcripts(), absent)
		settle.Absent = append(settle.Absent, slices.Sorted(maps.Keys(absent))...)
	}
	factor, err := strconv.ParseFloat(profile.Scale, 64)
	if err != nil {
		factor = 1
	}
	if err := w.collectStep(ctx, phase.Name, index, factor); err != nil {
		return err
	}
	// The step's second /varz read of each server, and the first of the next step's.
	if w.audit != nil {
		if err := w.audit.engine.CloseStep(ctx, phase.Name, index); err != nil {
			return err
		}
	}
	_, err = w.sampleConsumers(ctx, time.Time{})
	if err == nil && last && w.driver().observed() {
		w.recordMu.Lock()
		settle.Consumers = w.lastConsumers
		w.recordMu.Unlock()
		w.stepSettle = settle
	}
	return err
}

// bindRole has id claim role through its listener and records it as the role's holder, for the
// workload's sessions and the recipient ledger. A session carried from an earlier step keeps the
// roles it holds, so a role its holder already holds asks the listener nothing.
func (w *loadWorkload) bindRole(ctx context.Context, sessions *workloadSessions, role, id string) error {
	sessions.mu.Lock()
	bound := sessions.roles[role] == id
	sessions.mu.Unlock()
	if bound {
		return nil
	}
	if _, ok := sessions.spec(id); !ok {
		return fmt.Errorf("load workload: role holder %s is absent", id)
	}
	if err := sessions.workloadDriver.BindRole(ctx, id, role); err != nil {
		return err
	}
	sessions.mu.Lock()
	sessions.roles[role] = id
	sessions.mu.Unlock()
	w.ledger.PutRole(RoleRecord{Role: role, HolderSessionID: id, KeptCopy: true})
	return nil
}

// settleDeliveries waits until every delivery of the messages stored after firstSeq has its frame,
// or until, polling every 100 milliseconds.
func (w *loadWorkload) settleDeliveries(ctx context.Context, sessions *workloadSessions, firstSeq uint64, until time.Time) error {
	if !time.Now().Before(until) {
		return nil
	}
	absent := sessions.absentSessions()
	for {
		stored := w.tracker.StoredAfter(firstSeq)
		if len(stored) == 0 {
			return nil
		}
		counts := (DeliveryAccounting{}).CountStorageToReceipt(stored, w.eligibility(), sessions.Transcripts(), absent)
		if counts.Lost == 0 || !time.Now().Before(until) {
			return nil
		}
		w.progress.polled()
		if err := w.lastEvent.sleep(ctx, min(100*time.Millisecond, time.Until(until))); err != nil {
			return err
		}
	}
}

// faultContext is the run's own fault injection points, for a run whose options supply none:
// count_at_send's raw /metrics reads of each live listener, each kept as an object, and its check
// that every live listener runs the build with the tag envoyharnessfault; and the four store
// faults on the step's sessions and the run's stream, whose waits are the event context e's.
func (w *loadWorkload) faultContext(sessions *workloadSessions, e *EventContext) *FaultContext {
	return &FaultContext{ReadListenerMetrics: w.readListenerMetrics, CountAtSendBuild: w.countAtSendBuild,
		LosePublishAnswer: w.losePublishAnswer(sessions, e), PauseFormerHolder: w.pauseFormerHolderOf(sessions),
		TransferUnreadMail: w.transferUnreadMail(sessions), ExpireStream: w.expireStream(sessions)}
}

// The store faults' sizes and waits (README.md, the store fault rows).
const (
	// faultMessages is how many marked messages paused_former_holder publishes to the role before
	// the claim, and again after it, role_transfer_unread_mail publishes before the claim, and
	// expired_or_restored_stream sends its target.
	faultMessages = driveRoleMessages
	// faultExpiryAge is the MaxAge expired_or_restored_stream sets on the notification stream. The
	// server then removes every message older than it across the whole stream, at once and for as
	// long as the setting holds, which is until the listener's keeper puts the deployment's MaxAge
	// back, within one keeper period: so the fault removes only what has gone unread that long.
	faultExpiryAge = 10 * time.Second
	// faultExpiryWait is the offset of expired_or_restored_stream's second step, which lowers MaxAge,
	// from its first, which sends its messages, each step at its offset from the measured window's
	// start (StoreFaultStep): past faultExpiryAge, so its messages, unread since, are among those the
	// server removes.
	faultExpiryWait = 20 * time.Second
	// faultKeeperPeriod is the listener's keeper period (internal/bus keeper.go,
	// defaultKeepInterval): at most this long after the fault lowers MaxAge, the keeper puts the
	// deployment's stream settings back.
	faultKeeperPeriod = 30 * time.Second
	// faultFinalizeBound bounds a planted fault's finalize: its reads after the settle, among them
	// expired_or_restored_stream's reads of MaxAge for up to two keeper periods.
	faultFinalizeBound = 2*faultKeeperPeriod + 30*time.Second
)

// faultMarker is the text that marks the messages of the store fault name that acted at at, which
// each of its messages carries and the stream's copy of it keeps.
func (w *loadWorkload) faultMarker(name string, at time.Time) string {
	return fmt.Sprintf("fault %s seed %d at %d", name, w.oc.Run.Run.Seed, at.UnixNano())
}

// markedMessages are the messages stored after fence on a subject on takes whose body carries
// marker, each read from the stream once after the stream observer has read to the stream's last
// message. A message gone before its read is no message of the fault's it can confirm.
func (w *loadWorkload) markedMessages(ctx context.Context, fence uint64, marker string, on func(subject string) bool) ([]FaultMessage, error) {
	found := []FaultMessage{}
	if _, err := w.drainStream(ctx); err != nil {
		return found, err
	}
	for _, m := range w.tracker.storedAfterMatching(fence, on) {
		raw, err := w.legacy.GetMsg(bus.Stream, m.StreamSeq, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return found, fmt.Errorf("read stored message %d: %w", m.StreamSeq, err)
		}
		if bytes.Contains(raw.Data, []byte(marker)) {
			found = append(found, FaultMessage{StreamSeq: m.StreamSeq, Subject: m.Subject, EventID: m.EventID, SenderSession: m.SenderSession, StoredAt: m.StoredAt})
		}
	}
	return found, nil
}

// readRoleClaim reads role's claim from the role claim store (bus.RoleClaimBucket) under the key
// the listener writes for it: an unclaimed role is a claim read that found none.
func (w *loadWorkload) readRoleClaim(ctx context.Context, role string) (*RoleClaimRead, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return nil, err
	}
	read := &RoleClaimRead{Role: role, Key: claim.Key}
	kv, err := w.js.KeyValue(ctx, bus.RoleClaimBucket)
	if err != nil {
		return nil, fmt.Errorf("the role claim store: %w", err)
	}
	entry, err := kv.Get(ctx, claim.Key)
	read.At = time.Now().UTC()
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return read, nil
	}
	if err != nil {
		return nil, fmt.Errorf("role %s's claim: %w", role, err)
	}
	decoded, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		return nil, fmt.Errorf("role %s's claim: %w", role, err)
	}
	read.Found, read.Holder, read.Revision = true, decoded.HolderSessionID, entry.Revision()
	return read, nil
}

// readSessionConsumer reads session's consumer on the stream, the one the listener made for it
// (bus.SessionConsumerName), and counts messages on the session's own agent subject above its
// acknowledgement floor: the ones it has not read.
func (w *loadWorkload) readSessionConsumer(ctx context.Context, session string, messages []FaultMessage) (*SessionConsumerRead, error) {
	name, ok := bus.SessionConsumerName(session)
	if !ok {
		return nil, fmt.Errorf("session %s can have no consumer", session)
	}
	info, err := w.legacy.ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	if err != nil {
		return nil, fmt.Errorf("session %s's consumer %s: %w", session, name, err)
	}
	read := &SessionConsumerRead{Session: session, Consumer: name, NumPending: info.NumPending, NumAckPending: info.NumAckPending,
		AckFloor: info.AckFloor.Stream, At: time.Now().UTC()}
	for _, m := range messages {
		if onAgentSubject(m.Subject, session) && m.StreamSeq > read.AckFloor {
			read.Unread++
		}
	}
	return read, nil
}

// faultRoleSessions are a role fault's role and its holder (drivenRole), the session that takes
// the role, and a third session that publishes to it, each running and reading its frames.
func faultRoleSessions(sessions *workloadSessions) (role, former, next, sender string, err error) {
	role, former = sessions.drivenRole()
	if role == "" {
		return "", "", "", "", errors.New("the step has bound no role")
	}
	if next = sessions.otherSession(former); next == "" {
		return "", "", "", "", fmt.Errorf("no session but %s reads its frames to take %s", former, role)
	}
	if sender = sessions.otherSession(former, next); sender == "" {
		return "", "", "", "", fmt.Errorf("no third session beside %s and %s reads its frames to publish to %s", former, next, role)
	}
	return role, former, next, sender, nil
}

// publishMarked publishes count role messages numbered from first, each carrying act's marker,
// from sender through its listener, and records each send as sender read it.
func publishMarked(ctx context.Context, sessions *workloadSessions, act *StoreFaultAct, sender string, first, count int) {
	for i := first; i < first+count; i++ {
		err := sessions.workloadDriver.SendRole(ctx, sender, act.Role, fmt.Sprintf("%s %d", act.Marker, i))
		act.Sends = append(act.Sends, faultSend(sender, contracts.RoleTopicPrefix+act.Role, err, time.Now().UTC()))
	}
}

// roleFaultSubject takes the subjects a role fault's messages are stored on: the former and the
// new holder's own agent subjects, and the role's kept lane.
func roleFaultSubject(role, former, next string) func(string) bool {
	return func(subject string) bool {
		if kept, _, ok := bus.ParseKeptRoleSubject(subject); ok {
			return kept == role
		}
		return onAgentSubject(subject, former) || onAgentSubject(subject, next)
	}
}

// claimRole is a role fault's recorded act: next claims role with the listener's hard claim, last
// claim wins, through the run's role binding, and the act records when the claim landed and
// whether the driver held former disconnected then.
func (w *loadWorkload) claimRole(ctx context.Context, sessions *workloadSessions, act *StoreFaultAct, former, next string) error {
	if err := w.bindRole(ctx, sessions, act.Role, next); err != nil {
		return err
	}
	claim := &FaultClaim{Session: next, Role: act.Role, At: time.Now().UTC()}
	disconnected, err := sessions.Disconnected(former)
	if err != nil {
		return err
	}
	claim.FormerHolderDisconnected, act.Claim = disconnected, claim
	return nil
}

// reconnectTarget reconnects the session act disconnected where no step reconnected it.
func reconnectTarget(sessions *workloadSessions) func(context.Context, StoreFaultAct) error {
	return func(ctx context.Context, act StoreFaultAct) error {
		if act.DisconnectedAt == nil || act.ReconnectedAt != nil {
			return nil
		}
		return sessions.ReconnectSession(ctx, act.Target)
	}
}

// losePublishAnswer is lost_publish_answer: a running session that reads its frames sends one
// marked message to another through an answer hop on its own path to its listener, with its own
// listener client's bearer and HTTP client. The hop forwards the request whole, waits for the
// listener's answer, discards it and cuts the sender, so the sender's outcome is unknown while the
// listener stored the message. The listener's status is the hop's record of the answer.
func (w *loadWorkload) losePublishAnswer(sessions *workloadSessions, e *EventContext) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) error {
			sender := sessions.otherSession()
			target := sessions.otherSession(sender)
			if sender == "" || target == "" {
				return errors.New("lost_publish_answer needs two running sessions that read their frames")
			}
			spec, _ := sessions.spec(sender)
			listener := w.clients[spec.Listener]
			if listener == nil {
				return fmt.Errorf("no client of listener %s, %s's", spec.Listener, sender)
			}
			address, err := url.Parse(listener.URL)
			if err != nil {
				return err
			}
			hop, err := newAnswerHop(address, e.bound())
			if err != nil {
				return err
			}
			act.Target, act.Marker = target, w.faultMarker("lost_publish_answer", act.ActedAt)
			if act.Fence, err = w.drainStream(ctx); err != nil {
				return errors.Join(err, hop.Close())
			}
			body := agentMessage(sender, act.Marker)
			body.DedupeKey = fmt.Sprintf("load-fault-lost-answer-%d", act.ActedAt.UnixNano())
			client := &listenerclient.Client{URL: hop.URL(), Token: listener.Token, HTTP: listener.HTTP}
			sendErr := client.Send(ctx, listenerwire.SendRequest{MessageBody: body, TargetSession: target})
			act.Sends = append(act.Sends, faultSend(sender, target, sendErr, time.Now().UTC()))
			closeErr := hop.Close()
			if answers := hop.Answers(); len(answers) > 0 {
				act.ListenerStatus = &answers[0]
			}
			if closeErr != nil {
				return fmt.Errorf("the answer hop: %w", closeErr)
			}
			act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool { return onAgentSubject(subject, target) })
			return err
		}}},
		Committed: w.committedRead(false),
	}
}

// pauseFormerHolder is paused_former_holder: the role's holder is paused as a communication pause
// (DisconnectSession: its connection closes and its registrations and frame reads stop, with no
// deregistration, its epoch, client instance, roles and resume point kept); a third session
// publishes marked role messages; another session claims the role as the recorded act; the third
// publishes as many again; and the former holder resumes with its retained identity
// (ReconnectSession). The role's claim is read from the claim store before and after.
func (w *loadWorkload) pauseFormerHolder(sessions *workloadSessions) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) error {
			role, former, next, sender, err := faultRoleSessions(sessions)
			if err != nil {
				return err
			}
			act.Role, act.Target, act.Marker = role, former, w.faultMarker("paused_former_holder", act.ActedAt)
			if act.HoldersBefore, err = w.readRoleClaim(ctx, role); err != nil {
				return err
			}
			if act.Fence, err = w.drainStream(ctx); err != nil {
				return err
			}
			if err := sessions.DisconnectSession(ctx, former); err != nil {
				return err
			}
			act.DisconnectedAt = new(time.Now().UTC())
			publishMarked(ctx, sessions, act, sender, 0, faultMessages)
			if err := w.claimRole(ctx, sessions, act, former, next); err != nil {
				return err
			}
			publishMarked(ctx, sessions, act, sender, faultMessages, faultMessages)
			if err := sessions.ReconnectSession(ctx, former); err != nil {
				return err
			}
			act.ReconnectedAt = new(time.Now().UTC())
			if act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, roleFaultSubject(role, former, next)); err != nil {
				return err
			}
			act.HoldersAfter, err = w.readRoleClaim(ctx, role)
			return err
		}}},
		Committed: w.committedRead(true),
		Restore:   reconnectTarget(sessions),
	}
}

// transferUnreadMail is role_transfer_unread_mail: the role's holder stays connected and
// registered but reads nothing (an absent answer policy) while a third session publishes marked
// role messages to it; the read of its session consumer counts those it has not read; another
// session claims the role as the recorded act, and the listener copies the former holder's unread
// role messages to the role's kept lane; then the former holder's policy is restored. The role's
// claim is read from the claim store before and after.
func (w *loadWorkload) transferUnreadMail(sessions *workloadSessions) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) error {
			role, former, next, sender, err := faultRoleSessions(sessions)
			if err != nil {
				return err
			}
			act.Role, act.Target, act.Marker = role, former, w.faultMarker("role_transfer_unread_mail", act.ActedAt)
			spec, _ := sessions.spec(former)
			if act.HoldersBefore, err = w.readRoleClaim(ctx, role); err != nil {
				return err
			}
			if act.Fence, err = w.drainStream(ctx); err != nil {
				return err
			}
			if err := sessions.SetAnswerPolicy(former, AnswerPolicy{Absent: true}); err != nil {
				return err
			}
			act.PolicyBefore = &spec.Policy
			publishMarked(ctx, sessions, act, sender, 0, faultMessages)
			owed, err := w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool { return onAgentSubject(subject, former) })
			if err != nil {
				return err
			}
			if act.Unread, err = w.readSessionConsumer(ctx, former, owed); err != nil {
				return err
			}
			if err := w.claimRole(ctx, sessions, act, former, next); err != nil {
				return err
			}
			if act.HoldersAfter, err = w.readRoleClaim(ctx, role); err != nil {
				return err
			}
			if err := sessions.SetAnswerPolicy(former, spec.Policy); err != nil {
				return err
			}
			act.PolicyRestoredAt = new(time.Now().UTC())
			act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, roleFaultSubject(role, former, next))
			return err
		}}},
		Committed: w.committedRead(true),
		Restore: func(_ context.Context, act StoreFaultAct) error {
			if act.PolicyBefore == nil || act.PolicyRestoredAt != nil {
				return nil
			}
			return sessions.SetAnswerPolicy(act.Target, *act.PolicyBefore)
		},
	}
}

// expireStream is expired_or_restored_stream. Its first step disconnects a running session that
// reads its frames, so what is sent to it stays unread, and another session sends it marked
// messages. faultExpiryWait later, its second step lowers the notification stream's MaxAge to
// faultExpiryAge with a stream update of the configuration it read, the duplicate window lowered
// with it where it is longer (the server refuses a window longer than MaxAge), and nothing else
// changed; the server removes the messages older than that at once, and the step reads the stream
// again for the removal before the session reconnects. The committed read after the settle reads
// MaxAge back at its value before the act, for up to two keeper periods.
func (w *loadWorkload) expireStream(sessions *workloadSessions) StoreFaultInjector {
	committed := w.committedRead(false)
	return StoreFaultInjector{
		Steps: []StoreFaultStep{
			{Run: func(ctx context.Context, act *StoreFaultAct) error {
				target := sessions.otherSession()
				sender := sessions.otherSession(target)
				if target == "" || sender == "" {
					return errors.New("expired_or_restored_stream needs two running sessions that read their frames")
				}
				act.Target, act.Marker = target, w.faultMarker("expired_or_restored_stream", act.ActedAt)
				if err := sessions.DisconnectSession(ctx, target); err != nil {
					return err
				}
				act.DisconnectedAt = new(time.Now().UTC())
				var err error
				if act.Fence, err = w.drainStream(ctx); err != nil {
					return err
				}
				for i := range faultMessages {
					sendErr := sessions.workloadDriver.SendDirect(ctx, sender, target, fmt.Sprintf("%s %d", act.Marker, i))
					act.Sends = append(act.Sends, faultSend(sender, target, sendErr, time.Now().UTC()))
				}
				act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool { return onAgentSubject(subject, target) })
				return err
			}},
			{After: faultExpiryWait, Run: func(ctx context.Context, act *StoreFaultAct) error {
				stream, err := w.js.Stream(ctx, bus.Stream)
				if err != nil {
					return err
				}
				before, err := stream.Info(ctx)
				if err != nil {
					return err
				}
				read := &StreamExpiryRead{MaxAgeBefore: before.Config.MaxAge, DuplicatesBefore: before.Config.Duplicates, FirstSeqBefore: before.State.FirstSeq,
					Gone: []uint64{}, Remaining: []uint64{}}
				act.Expiry = read
				if read.MaxAgeBefore != 0 && read.MaxAgeBefore <= faultExpiryAge {
					return fmt.Errorf("the stream's MaxAge %v is already at most %v", read.MaxAgeBefore, faultExpiryAge)
				}
				config := before.Config
				config.MaxAge = faultExpiryAge
				config.Duplicates = min(config.Duplicates, faultExpiryAge)
				read.MaxAgeSet, read.DuplicatesSet = config.MaxAge, config.Duplicates
				if _, err := w.js.UpdateStream(ctx, config); err != nil {
					return fmt.Errorf("lower the stream's MaxAge: %w", err)
				}
				read.LoweredAt = time.Now().UTC()
				after, err := stream.Info(ctx)
				if err != nil {
					return err
				}
				read.FirstSeqAfter = after.State.FirstSeq
				for _, m := range act.Stored {
					_, err := w.legacy.GetMsg(bus.Stream, m.StreamSeq, nats.Context(ctx))
					switch {
					case errors.Is(err, nats.ErrMsgNotFound):
						read.Gone = append(read.Gone, m.StreamSeq)
					case err != nil:
						return fmt.Errorf("read stored message %d: %w", m.StreamSeq, err)
					default:
						read.Remaining = append(read.Remaining, m.StreamSeq)
					}
				}
				read.ReadAt = time.Now().UTC()
				if err := sessions.ReconnectSession(ctx, act.Target); err != nil {
					return err
				}
				act.ReconnectedAt = new(time.Now().UTC())
				return nil
			}},
		},
		Committed: func(ctx context.Context, act StoreFaultAct) (StoreFaultCommitted, error) {
			read, err := committed(ctx, act)
			if err != nil {
				return read, err
			}
			if act.Expiry == nil {
				return read, errors.New("the act read no MaxAge before it lowered it")
			}
			read.MaxAge, err = w.maxAgeRestored(ctx, act.Expiry.MaxAgeBefore)
			return read, err
		},
		Restore: reconnectTarget(sessions),
	}
}

// committedRead is a store fault's committed-effect read after the settle: each of the act's
// stored messages read again by its stream sequence (found, with the event id its body names, or
// gone, an empty observation; any other answer is missing evidence), and, with keptLane, each
// message on the role's kept lane after the act's fence whose body carries the marker and that the
// act did not already hold, a copy the listener made.
func (w *loadWorkload) committedRead(keptLane bool) func(context.Context, StoreFaultAct) (StoreFaultCommitted, error) {
	return func(ctx context.Context, act StoreFaultAct) (StoreFaultCommitted, error) {
		read := StoreFaultCommitted{Messages: []FaultCommittedRead{}, Copies: []FaultMessage{}}
		held := map[uint64]bool{}
		for _, m := range act.Stored {
			held[m.StreamSeq] = true
			raw, err := w.legacy.GetMsg(bus.Stream, m.StreamSeq, nats.Context(ctx))
			if errors.Is(err, nats.ErrMsgNotFound) {
				read.Messages = append(read.Messages, FaultCommittedRead{StreamSeq: m.StreamSeq})
				continue
			}
			if err != nil {
				read.At = time.Now().UTC()
				return read, fmt.Errorf("read stored message %d: %w", m.StreamSeq, err)
			}
			var envelope listenerwire.Envelope
			if err := json.Unmarshal(raw.Data, &envelope); err != nil {
				read.At = time.Now().UTC()
				return read, fmt.Errorf("stored message %d is no envelope: %w", m.StreamSeq, err)
			}
			if envelope.EventID == "" {
				read.At = time.Now().UTC()
				return read, fmt.Errorf("stored message %d names no event id", m.StreamSeq)
			}
			read.Messages = append(read.Messages, FaultCommittedRead{StreamSeq: m.StreamSeq, Found: true, EventID: envelope.EventID})
		}
		if keptLane {
			copies, err := w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool {
				role, _, ok := bus.ParseKeptRoleSubject(subject)
				return ok && role == act.Role
			})
			for _, m := range copies {
				if !held[m.StreamSeq] {
					read.Copies = append(read.Copies, m)
				}
			}
			if err != nil {
				read.At = time.Now().UTC()
				return read, fmt.Errorf("the kept-lane scan: %w", err)
			}
		}
		read.At = time.Now().UTC()
		return read, nil
	}
}

// maxAgeRestored reads the stream's MaxAge until it is back at before, each second for up to two
// keeper periods, and answers the last read: a MaxAge not back by then is recorded, not hidden.
func (w *loadWorkload) maxAgeRestored(ctx context.Context, before time.Duration) (*MaxAgeRestoreRead, error) {
	read := &MaxAgeRestoreRead{BeforeS: before.Seconds()}
	deadline := time.Now().Add(2 * faultKeeperPeriod)
	for {
		info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
		if err != nil {
			return read, fmt.Errorf("read the stream's MaxAge: %w", err)
		}
		read.Reads, read.At, read.ReadS = read.Reads+1, time.Now().UTC(), info.Config.MaxAge.Seconds()
		read.Restored = info.Config.MaxAge == before
		if read.Restored || !time.Now().Before(deadline) {
			return read, nil
		}
		if err := workloadSleep(ctx, time.Second); err != nil {
			return read, err
		}
	}
}

// readListenerMetrics reads GET /metrics of each live listener replica, when ("before" or "after")
// count_at_send's window, and stores each complete body as the read /metrics-<when>. A refusal,
// empty body or body-read error is an error, never an empty read or partial snapshot.
func (w *loadWorkload) readListenerMetrics(ctx context.Context, when string) ([]ListenerMetricsRead, error) {
	replicas := w.liveReplicas()
	if len(replicas) == 0 {
		return nil, errors.New("count_at_send: no live listener to read /metrics of")
	}
	reads := make([]ListenerMetricsRead, 0, len(replicas))
	for _, replica := range replicas {
		client := w.clients[replica.InstanceID]
		if client == nil {
			return reads, fmt.Errorf("count_at_send: listener %s has no client", replica.InstanceID)
		}
		body, err := client.Metrics(ctx)
		at := time.Now().UTC()
		if err != nil {
			return reads, fmt.Errorf("count_at_send: listener %s's /metrics %s the window: %w", replica.InstanceID, when, err)
		}
		if len(body) == 0 {
			return reads, fmt.Errorf("count_at_send: listener %s answered an empty /metrics %s the window", replica.InstanceID, when)
		}
		ref, err := w.storeRead(ctx, replica.InstanceID, "/metrics-"+when, body)
		if err != nil {
			return reads, err
		}
		reads = append(reads, ListenerMetricsRead{InstanceID: replica.InstanceID, At: at, Body: body, Object: ref})
	}
	return reads, nil
}

// countAtSendBuild refuses unless every live listener generation runs a build whose tags hold
// faultBuildTag, and answers each such build's identity: its program, its commit or digest, its
// tags and its binary's SHA-256 from the run's build results, with the instances that run it.
func (w *loadWorkload) countAtSendBuild() (any, error) {
	replicas := w.liveReplicas()
	if len(replicas) == 0 {
		return nil, errors.New("count_at_send: no live listener")
	}
	w.oc.Recorder.mu.Lock()
	results := slices.Clone(w.oc.Recorder.builds)
	w.oc.Recorder.mu.Unlock()
	type taggedBuild struct {
		Program      string   `json:"program"`
		Commit       *string  `json:"commit"`
		Digest       *string  `json:"digest"`
		Tags         []string `json:"tags"`
		BinarySHA256 string   `json:"binary_sha256"`
		Instances    []string `json:"instances"`
	}
	var builds []taggedBuild
	for _, replica := range replicas {
		program, _, ok := w.generationOf(replica.InstanceID)
		if !ok {
			return nil, fmt.Errorf("count_at_send: listener %s is no generation of the run", replica.InstanceID)
		}
		index := slices.IndexFunc(results, func(r BuildResult) bool { return r.Program == program.Program })
		if index < 0 {
			return nil, fmt.Errorf("count_at_send: listener %s runs no recorded build of %s", replica.InstanceID, program.Program)
		}
		result := results[index]
		if !slices.Contains(result.Tags, faultBuildTag) {
			return nil, fmt.Errorf("count_at_send: listener %s runs the %s build with tags %v, without %s", replica.InstanceID, result.Program, result.Tags, faultBuildTag)
		}
		if result.BinarySHA256 == nil {
			return nil, fmt.Errorf("count_at_send: the %s build records no binary SHA-256", result.Program)
		}
		if i := slices.IndexFunc(builds, func(b taggedBuild) bool { return b.Program == result.Program }); i >= 0 {
			builds[i].Instances = append(builds[i].Instances, replica.InstanceID)
			continue
		}
		builds = append(builds, taggedBuild{Program: result.Program, Commit: result.Commit, Digest: result.Digest, Tags: result.Tags,
			BinarySHA256: *result.BinarySHA256, Instances: []string{replica.InstanceID}})
	}
	return builds, nil
}

// programConnectionName is the NATS connection name of a program's generation: the record's
// connection_names, and the client the audit tally files that program's calls under. Every probe
// generation's is probeConnectionName.
func programConnectionName(program RunProgram, generation RunGeneration) string {
	if program.Program == programProbe {
		return probeConnectionName
	}
	return "envoy-" + program.Program + " " + generation.InstanceID
}

// auditConnectionName is the NATS connection name of the audit run's connection pinned to server.
func auditConnectionName(server string) string {
	return HarnessAuditUser + "-" + server
}

// sessionConnectionName is the NATS connection name of session id's own connection.
func sessionConnectionName(id string) string {
	return "session " + id
}

// workloadAudit is the audit run of a run with audit (RunFile.Audit): its tally, the reads it
// makes, the harness-sys connection those reads ask VARZ through, and its pinned connections.
type workloadAudit struct {
	engine *AuditEngine
	reads  AuditReads
	system *nats.Conn
	conns  []AuditConn
}

func connectPinnedAudit(cfg AuditConnectionConfig, sink AuditSink) (AuditConn, error) {
	conn, err := ConnectPinnedAuditServer(cfg, sink)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// startAudit begins the audit run before any program starts: one connection to each server as
// harness-audit, pinned to that server's own client port, readiness and each server's quiet point.
// The audit_skip_readiness knob makes the first /varz read precede readiness.
// It sets w.audit before anything can fail, so its caller closes what it opened.
func (w *loadWorkload) startAudit(ctx context.Context) error {
	spec, knobs := w.oc.Run.Run.Audit, w.oc.Run.Run.Knobs
	a := &workloadAudit{reads: w.opts.AuditReads}
	w.audit = a
	names := make([]string, 0, len(w.opts.Servers))
	for _, server := range w.opts.Servers {
		names = append(names, server.Name)
	}
	if a.reads == nil {
		urls := make([]string, 0, len(w.opts.Servers))
		monitors := make(map[string]string, len(w.opts.Servers))
		for _, server := range w.opts.Servers {
			urls = append(urls, "nats://"+server.hostPort(server.ClientPort))
			monitors[server.Name] = "http://" + server.hostPort(server.MonitorPort)
		}
		system, err := nats.Connect(strings.Join(urls, ","), nats.UserInfo(HarnessSysUser, w.secret), nats.Name(HarnessSysUser), nats.Timeout(5*time.Second))
		if err != nil {
			return fmt.Errorf("load audit: connect as %s: %w", HarnessSysUser, err)
		}
		a.system = system
		a.reads = AuditMonitorReads{Monitors: monitors, System: system}
	}
	noJS := []string{AccountSYS}
	if spec.NoJS {
		noJS = append(noJS, AccountNOJS)
	}
	known := map[string]string{HarnessAdminUser: ProgramHarness, HarnessSysUser: ProgramHarness, HarnessNOJSUser: ProgramHarness}
	for _, name := range names {
		known[auditConnectionName(name)] = ProgramHarness
	}
	// A run with an observer other than core has the observer connection, whose setup and
	// observation requests the tally names apart from the measured programs' (AuditTally.Observers),
	// and the settle's census read as the harness's reading user.
	if w.driver().observed() {
		known[HarnessObserverUser] = ProgramObserver
		known[HarnessUser] = ProgramHarness
	}
	// A generation's auxiliary clients choose their own names, so attribute them by their
	// authenticated user. The probe shares its holder session's user and stays name-attributed.
	users := map[string]string{}
	for _, program := range w.oc.Run.Run.Programs {
		kind := ProgramListener
		switch {
		case program.Program == programDispatch:
			kind = ProgramDispatch
		case program.Edge:
			kind = ProgramEdge
		case program.Program == programProbe:
			// The probe connects as its holder session's user (prepareCluster).
			kind = ProgramSession
		}
		for _, generation := range program.Generations {
			known[programConnectionName(program, generation)] = kind
			if program.Program != programProbe {
				users[generation.NATSUser] = programConnectionName(program, generation)
			}
			if operation, ok := w.operationUsers[generation.InstanceID]; ok {
				users[operation.Name] = programConnectionName(program, generation)
			}
		}
	}
	for _, user := range w.auth.Users {
		if user.Program == ProgramSession {
			known[sessionConnectionName(user.InstanceID)] = ProgramSession
		}
	}
	pending := AuditConnectionConfig{User: HarnessAuditUser, Password: w.secret}
	if spec.PendingLimits != nil {
		pending.PendingMsgs, pending.PendingBytes = spec.PendingLimits.Msgs, spec.PendingLimits.Bytes
	}
	if value, ok := knobs["audit_pending_limit"]; ok {
		limit, err := knobCount(value)
		if err != nil || limit == 0 {
			return fmt.Errorf("load audit: knob audit_pending_limit %v is not a count above 0", value)
		}
		pending.PendingMsgs = limit
	}
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: names, Accounts: w.auth.Accounts(), NoJetStreamAccounts: noJS, KnownClients: known, ClientUsers: users,
		MarkerPrefix: "envoyload-marker-", Reads: a.reads, Clock: w.opts.AuditClock,
		StoreObject: func(ctx context.Context, name string, data []byte) (ObjectRef, error) {
			return w.oc.Recorder.Store.InsertOnce(ctx, name, "application/json", data)
		},
	})
	if err != nil {
		return err
	}
	a.engine = engine
	connect := w.opts.AuditConnect
	if connect == nil {
		connect = connectPinnedAudit
	}
	for _, server := range w.opts.Servers {
		cfg := pending
		cfg.Server, cfg.URL = server.Name, "nats://"+server.hostPort(server.ClientPort)
		conn, err := connect(cfg, engine)
		if err != nil {
			return err
		}
		a.conns = append(a.conns, conn)
		if err := engine.Attach(conn); err != nil {
			return err
		}
	}
	if skip, _ := knobs["audit_skip_readiness"].(bool); !skip {
		if err := engine.CheckReadiness(ctx); err != nil {
			return err
		}
	}
	return engine.RecordQuietPoint(ctx)
}

// close closes the audit connections, which a run that reached its drain has closed already, and
// the harness-sys connection.
func (a *workloadAudit) close() {
	for _, conn := range a.conns {
		_ = conn.Close()
	}
	if a.system != nil {
		a.system.Close()
	}
}

// finishAudit ends the audit run in the common finalization order: it stops every program, awaits
// each one's Wait result, both EOFs and its spool's flush, runs the cleanup moment, closes the
// harness's own connection and the observer connection, and only then drains each server, reads
// its system VARZ and takes its marker (DrainAndClose), which also stores audit-subjects.json.
func (w *loadWorkload) finishAudit(ctx context.Context) error {
	return w.audit.engine.DrainAndClose(ctx, AuditShutdown{
		StopProducers:  w.stopPrograms,
		AwaitListeners: w.awaitPrograms,
		StopObservers:  w.stopObservers,
	})
}

// runEndStop is the driver's own end of the run (run_end_stop): SIGTERM to each listener still
// running, with its Wait result and both EOFs.
func (w *loadWorkload) runEndStop(ctx context.Context) error {
	if w.lastEvent == nil {
		return nil
	}
	record, err := RunEvent(ctx, w.lastEvent, ScheduledEvent{Name: "run_end_stop"})
	w.recordMu.Lock()
	w.events[record.Name] = append(w.events[record.Name], record)
	w.recordMu.Unlock()
	if err != nil {
		return err
	}
	return w.emit(ctx, "event", record)
}

// evaluatorStopBound bounds the evaluator's stop at a return before the run's end: Prometheus's
// last read and its exit at SIGTERM.
const evaluatorStopBound = 30 * time.Second

// workloadEvaluator is the run's rule evaluator (evaluator.go) and the reads of its Prometheus,
// which run on a goroutine of their own from the evaluator's start to its stop.
type workloadEvaluator struct {
	engine  *Evaluator
	started bool
	stopped bool
	cancel  context.CancelFunc
	read    chan error
}

// prepareEvaluator fetches the Prometheus release the harness checkout's `promtool` row pins,
// writes the evaluator's render and configuration with a target for each program generation the
// run starts (its first generation started) and the run file's rule_overrides, and records the
// rules and the release in the harness's identity. It starts nothing.
func (w *loadWorkload) prepareEvaluator(ctx context.Context) error {
	checkout := w.opts.HarnessCheckout
	if checkout == "" {
		top, err := exec.CommandContext(ctx, "git", "-C", w.opts.RepoDir, "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return fmt.Errorf("load workload: the harness checkout: %w", err)
		}
		checkout = strings.TrimSpace(string(top))
	}
	prometheus, err := FetchPrometheus(ctx, checkout, filepath.Join(w.oc.WorkDir, "prometheus", "prometheus"), w.opts.PrometheusFetch)
	if err != nil {
		return err
	}
	var targets []ScrapeTarget
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programDispatch && !w.oc.Run.Dispatch {
			continue
		}
		for i, generation := range program.Generations {
			targets = append(targets, ScrapeTarget{Program: program.Program, InstanceID: generation.InstanceID, Address: generation.Address, Started: i == 0})
		}
	}
	engine, err := NewEvaluator(EvaluatorConfig{
		Checkout: checkout, WorkDir: w.oc.WorkDir, Prometheus: prometheus, Targets: targets,
		Overrides: w.oc.Run.Run.RuleOverrides, Start: w.oc.Recorder.StartChild, HTTP: w.opts.HTTP,
		Address: w.opts.PrometheusAddress,
	})
	if err != nil {
		return err
	}
	w.evaluator = &workloadEvaluator{engine: engine}
	w.oc.Recorder.Harness.Rules, w.oc.Recorder.Harness.Prometheus = engine.HarnessRules(), prometheus.Identity()
	return nil
}

// startEvaluator starts the evaluator once the programs are up and their routes probed, stores
// each /metrics body it read at the start as metrics/<instance id>-0.prom, and reads Prometheus's
// answers on a goroutine of their own until the evaluator's stop.
func (w *loadWorkload) startEvaluator(ctx context.Context) error {
	e := w.evaluator
	if err := e.engine.Start(ctx); err != nil {
		return err
	}
	e.started = true
	for _, m := range e.engine.Record().MetricsAtStart {
		if m.Body == nil {
			continue
		}
		if _, err := w.oc.Recorder.Store.InsertOnce(ctx, "metrics/"+m.InstanceID+"-0.prom", octetStream, m.Body); err != nil {
			return err
		}
	}
	readCtx, cancel := context.WithCancel(ctx)
	e.cancel, e.read = cancel, make(chan error, 1)
	go func() { e.read <- e.engine.Read(readCtx) }()
	return nil
}

// stop ends the evaluator's reads, awaits their end and stops its Prometheus, once, answering the
// reads' error joined with the stop's. It is nothing for a run that prepared no evaluator.
func (e *workloadEvaluator) stop(ctx context.Context) error {
	if e == nil || e.stopped {
		return nil
	}
	e.stopped = true
	var err error
	if e.read != nil {
		e.cancel()
		err = <-e.read
	}
	return errors.Join(err, e.engine.Stop(ctx))
}

// programChildren are the processes of every program generation the run started.
func (w *loadWorkload) programChildren() []*ProcessSpool {
	var children []*ProcessSpool
	for _, program := range w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			if child := w.children[generation.InstanceID]; child != nil {
				children = append(children, child)
			}
		}
	}
	return children
}

// stopPrograms stops the producers: run_end_stop for the listeners, then SIGTERM to each other
// program still running, Dispatch and the edge listeners among them.
func (w *loadWorkload) stopPrograms(ctx context.Context) error {
	if err := w.runEndStop(ctx); err != nil {
		return err
	}
	var errs []error
	for _, child := range w.programChildren() {
		if err := child.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// awaitPrograms awaits each program's Wait result, both EOFs and its spool's flush, and records
// when it ended.
func (w *loadWorkload) awaitPrograms(ctx context.Context) error {
	var errs []error
	for _, child := range w.programChildren() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-child.Done():
		}
		output := child.Output()
		w.recordMu.Lock()
		for _, program := range w.programs {
			if program["instance_id"] == output.InstanceID && program["ended_at"] == nil {
				program["ended_at"] = output.WaitResult.At
			}
		}
		w.recordMu.Unlock()
		if problems := output.Problems(); len(problems) > 0 {
			errs = append(errs, fmt.Errorf("load workload: %s", strings.Join(problems, "; ")))
		}
	}
	return errors.Join(errs...)
}

// auditAPITotal is the sum of each server's api.total, read through the audit run's reads.
func (w *loadWorkload) auditAPITotal(ctx context.Context) (uint64, error) {
	var total uint64
	for _, server := range w.opts.Servers {
		raw, err := w.audit.reads.Varz(ctx, server.Name)
		if err != nil {
			return 0, fmt.Errorf("load audit: %s /varz: %w", server.Name, err)
		}
		varz, err := ParseVarz(raw)
		if err != nil {
			return 0, fmt.Errorf("load audit: %s /varz: %w", server.Name, err)
		}
		total += varz.JetStream.Stats.API.Total
	}
	return total, nil
}

// sendNoJSRequests makes nojs_requests' JetStream API requests ($JS.API.INFO) from NOJS as
// harness-nojs: share of the step's calls, the servers' api.total change since the step's
// schedule began (from, at since) projected over the schedule's whole duration.
func (w *loadWorkload) sendNoJSRequests(ctx context.Context, share float64, since time.Time, from uint64, duration time.Duration) (NoJSRequests, error) {
	now, err := w.auditAPITotal(ctx)
	if err != nil {
		return NoJSRequests{}, fmt.Errorf("nojs_requests: %w", err)
	}
	elapsed := time.Since(since)
	if now <= from || elapsed <= 0 {
		return NoJSRequests{}, errors.New("nojs_requests: the step has made no JetStream API call to take a share of")
	}
	requests := int(math.Ceil(share * float64(now-from) * duration.Seconds() / elapsed.Seconds()))
	conn, err := nats.Connect(w.natsURLs(HarnessNOJSUser), nats.Name(HarnessNOJSUser), nats.Timeout(5*time.Second))
	if err != nil {
		return NoJSRequests{}, fmt.Errorf("nojs_requests: connect as %s: %w", HarnessNOJSUser, err)
	}
	defer conn.Close()
	subject := authJSAPI + "INFO"
	started := time.Now()
	answered := 0
	var firstErr error
	for range requests {
		requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := conn.RequestWithContext(requestCtx, subject, nil)
		cancel()
		if err == nil {
			answered++
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	took := max(time.Since(started), time.Microsecond)
	result := NoJSRequests{Requests: requests, RatePerS: float64(requests) / took.Seconds(), Evidence: []EventEvidence{{
		Kind: "nojs_requests", At: time.Now().UTC(), Detail: string(workloadRaw(map[string]any{
			"subject": subject, "user": HarnessNOJSUser, "account": AccountNOJS, "requests": requests, "answered": answered,
			"step_calls": now - from, "step_elapsed_s": elapsed.Seconds(), "step_duration_s": duration.Seconds(),
		})),
	}}}
	if answered < requests {
		return result, fmt.Errorf("nojs_requests: %d of %d requests from %s had no answer: %w", requests-answered, requests, AccountNOJS, firstErr)
	}
	return result, nil
}

// stepHasDrive is whether events hold a drive event (RegisteredEventMakers).
func stepHasDrive(events []ScheduledEvent) bool {
	kinds := RegisteredEventMakers()
	return slices.ContainsFunc(events, func(event ScheduledEvent) bool { return kinds[event.Name] == "drive" })
}

// driveHooks are the hooks of a step's drives over the run's own programs, sessions and NATS.
func (w *loadWorkload) driveHooks(e *EventContext, sessions *workloadSessions, schedule Schedule, bindRole func(context.Context, string, string) error) *DriveHooks {
	hooks := &DriveHooks{Knobs: w.oc.Run.Run.Knobs, Interest: w.interestHooks(), Handback: w.handbackHooks(e), RoleLane: w.roleLaneHooks()}
	for _, build := range w.oc.Run.Builds {
		if build.Program == programListener {
			hooks.Build = cmp.Or(build.Digest, build.Commit)
			break
		}
	}
	hooks.Log = func(ctx context.Context, program string) ([]byte, error) {
		child := w.driveLogChild(program)
		if child == nil {
			return nil, fmt.Errorf("load workload: no running %s to read the log of", program)
		}
		reader, ok := w.oc.Recorder.Store.(ObjectReader)
		if !ok {
			return nil, errors.New("load workload: the attempt's store reads nothing back")
		}
		return child.Snapshot(ctx, reader)
	}
	hooks.Publish = func(ctx context.Context, subject string, data []byte) error {
		return w.publishFlushed(ctx, w.conn, subject, data)
	}
	if len(schedule.Roles) > 0 {
		role := schedule.Roles[0]
		hooks.Role.Key = scheduleRoleID(role.ID)
		for _, session := range schedule.Sessions {
			if session.ID != role.Session {
				hooks.Role.OtherSessionSubject = contracts.LegacyAgentSubject(scheduleSessionID(session.ID))
				break
			}
		}
	}
	hooks.RoleHolderKill = func(ctx context.Context) (RoleHolderKillReads, error) {
		return w.roleHolderKill(ctx, e, sessions, bindRole)
	}
	hooks.HeldMention = func(ctx context.Context) (HeldMentionReads, error) {
		return w.heldMention(ctx, e, sessions)
	}
	hooks.TwoFailedRequests = w.twoFailedRequests
	hooks.ResendInProcess = func(ctx context.Context) ([]DriveAnswer, error) {
		return w.resendInProcess(ctx, e)
	}
	hooks.WebhookReplayInProcess = func(ctx context.Context) ([]DriveAnswer, error) {
		return w.webhookReplayInProcess(ctx, e)
	}
	hooks.RoleCopies = func(ctx context.Context, eventID string) (RoleCopies, error) {
		return w.roleCopies(ctx, e, sessions, hooks.Role, eventID)
	}
	return hooks
}

// driveLogChild is the process whose log a drive of program reads: the first listener the
// sessions can be assigned to, or the first generation of Dispatch.
func (w *loadWorkload) driveLogChild(program string) *ProcessSpool {
	if program == programListener {
		if replicas := w.liveReplicas(); len(replicas) > 0 {
			return w.children[replicas[0].InstanceID]
		}
		return nil
	}
	for _, p := range w.oc.Run.Run.Programs {
		if p.Program == program && len(p.Generations) > 0 {
			return w.children[p.Generations[0].InstanceID]
		}
	}
	return nil
}

// driveInterestSession is the session of interest_registration's own registration.
const driveInterestSession = "load-drive-interest"

// interestTopics are n topics whose JSON list is totalBytes bytes: two brackets, n-1 commas and
// each topic between its two quotes.
func interestTopics(n, totalBytes int) ([]string, error) {
	if n <= 0 {
		return nil, errors.New("interest_registration: the topics are not above 0")
	}
	topics := make([]string, n)
	left := totalBytes - 2 - (n - 1) - 2*n
	for i := range topics {
		topics[i] = "notifications.load.drive.interest." + strconv.Itoa(i)
		left -= len(topics[i])
	}
	if left < 0 {
		return nil, fmt.Errorf("interest_registration: %d topics need more than %d bytes", n, totalBytes)
	}
	for i := range topics {
		pad := left / n
		if i < left%n {
			pad++
		}
		topics[i] += strings.Repeat("x", pad)
	}
	return topics, nil
}

// interestHooks register interest_registration's session with the first listener the sessions
// can be assigned to, send its heartbeat (the same registration again), remove its interest record
// (an unsubscribe of all its topics, the drive's interest removal, which is no session end), and
// list its keys of the interest store: its record, and each of its chunks (kvchunk's =chunk.).
func (w *loadWorkload) interestHooks() InterestDriveHooks {
	var topics []string
	// epoch is minted at the drive's registration, and its registrations name it as their client
	// instance too.
	epoch := ""
	client := func() (*listenerclient.Client, error) {
		if replicas := w.liveReplicas(); len(replicas) > 0 {
			return w.clients[replicas[0].InstanceID], nil
		}
		return nil, errors.New("interest_registration: no live listener")
	}
	answer := func(request, route string, err error) (DriveAnswer, error) {
		read := DriveAnswer{Request: request, Subject: route, At: time.Now().UTC()}
		var refusal *listenerclient.Refusal
		switch {
		case errors.As(err, &refusal):
			read.Status, read.Error = refusal.Status, err.Error()
		case err != nil:
			return read, err
		default:
			read.Status = http.StatusOK
		}
		return read, nil
	}
	subscribe := func(ctx context.Context, request string) (DriveAnswer, error) {
		c, err := client()
		if err != nil {
			return DriveAnswer{}, err
		}
		_, err = c.Subscribe(ctx, listenerwire.SubscribeRequest{
			SessionID: driveInterestSession, Dir: "/work/" + driveInterestSession, Title: "load " + driveInterestSession,
			Topics: topics, SelfSubscribed: true, Capabilities: []string{},
			Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: epoch},
			ClientInstanceID: epoch,
		})
		return answer(request, "/v1/interests/subscribe", err)
	}
	return InterestDriveHooks{
		Register: func(ctx context.Context, n, totalBytes int) (DriveAnswer, error) {
			var err error
			if topics, err = interestTopics(n, totalBytes); err != nil {
				return DriveAnswer{}, err
			}
			epoch = driveInterestSession + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			return subscribe(ctx, "register")
		},
		Heartbeat: func(ctx context.Context) (DriveAnswer, error) { return subscribe(ctx, "heartbeat") },
		RemoveInterest: func(ctx context.Context) (DriveAnswer, error) {
			c, err := client()
			if err != nil {
				return DriveAnswer{}, err
			}
			_, err = c.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: driveInterestSession})
			return answer("remove_interest", "/v1/interests/unsubscribe", err)
		},
		Keys: func(ctx context.Context) ([]string, error) {
			kv, err := w.js.KeyValue(ctx, bus.InterestBucket)
			if err != nil {
				return nil, err
			}
			lister, err := kv.ListKeysFiltered(ctx, driveInterestSession, driveInterestSession+"=chunk.>")
			if err != nil {
				return nil, err
			}
			defer func() { _ = lister.Stop() }()
			keys := []string{}
			for key := range lister.Keys() {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			return slices.Compact(keys), nil
		},
	}
}

// drainStream has the stream observer read to the stream's last message, and answers its
// sequence.
func (w *loadWorkload) drainStream(ctx context.Context) (uint64, error) {
	info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return info.State.LastSeq, w.tracker.DrainTo(ctx, info.State.LastSeq)
}

// driveRoleMessages is how many role messages role_holder_kill stores for the holder it kills.
const driveRoleMessages = 3

// roleHolderKill is role_holder_kill's act: the holder of the step's first role reads nothing
// from now on while role messages are stored on its own agent subject, the holder dies without
// deregistering, another session claims the role, and the read is each copy of the owed messages
// that session received within the settle bound.
func (w *loadWorkload) roleHolderKill(ctx context.Context, e *EventContext, sessions *workloadSessions, bindRole func(context.Context, string, string) error) (RoleHolderKillReads, error) {
	reads := RoleHolderKillReads{Owed: []string{}, Received: []DriveMessage{}}
	role, holder := sessions.drivenRole()
	if role == "" {
		return reads, errors.New("the step has bound no role")
	}
	next := sessions.otherSession(holder)
	if next == "" {
		return reads, fmt.Errorf("no session but %s reads its frames to take %s", holder, role)
	}
	if err := sessions.SetAnswerPolicy(holder, AnswerPolicy{Absent: true}); err != nil {
		return reads, err
	}
	before, err := w.drainStream(ctx)
	if err != nil {
		return reads, err
	}
	holderSpec, _ := sessions.spec(holder)
	client := w.clients[holderSpec.Listener]
	for i := range driveRoleMessages {
		if err := client.Publish(ctx, listenerwire.PublishRequest{
			MessageBody: listenerwire.MessageBody{Source: "agent", Message: fmt.Sprintf("role_holder_kill %d", i)},
			Topic:       contracts.RoleTopicPrefix + role,
		}); err != nil {
			return reads, err
		}
	}
	if _, err := w.drainStream(ctx); err != nil {
		return reads, err
	}
	for _, message := range w.tracker.StoredAfter(before) {
		if message.EventID != "" && onAgentSubject(message.Subject, holder) {
			reads.Owed = append(reads.Owed, message.EventID)
		}
	}
	if len(reads.Owed) == 0 {
		return reads, fmt.Errorf("no role message of %s was stored on %s's own subject", role, holder)
	}
	if err := sessions.DisconnectSession(ctx, holder); err != nil {
		return reads, err
	}
	if err := bindRole(ctx, role, next); err != nil {
		return reads, err
	}
	owed := map[string]bool{}
	for _, id := range reads.Owed {
		owed[id] = true
	}
	deadline := time.Now().Add(e.bound())
	for {
		if _, err := w.drainStream(ctx); err != nil {
			return reads, err
		}
		reads.Received = w.receivedCopies(sessions, next, before, func(message StoredMessage) bool { return owed[message.EventID] })
		got := map[string]bool{}
		for _, received := range reads.Received {
			got[received.EventID] = true
		}
		if len(got) == len(owed) || !time.Now().Before(deadline) {
			return reads, nil
		}
		if err := e.sleep(ctx, 100*time.Millisecond); err != nil {
			return reads, err
		}
	}
}

// receivedCopies are the frames receiver read of the stored messages after sequence after that
// match takes, each under its stored message's event id, with kept_lane as the path of a copy from
// a role's kept lane.
func (w *loadWorkload) receivedCopies(sessions *workloadSessions, receiver string, after uint64, match func(StoredMessage) bool) []DriveMessage {
	stored := map[uint64]StoredMessage{}
	for _, message := range w.tracker.StoredAfter(after) {
		if match(message) {
			stored[message.StreamSeq] = message
		}
	}
	copies := []DriveMessage{}
	for _, frame := range sessions.Transcripts() {
		message, ok := stored[frame.StreamSeq]
		if !ok || frame.SessionID != receiver {
			continue
		}
		path := ""
		if strings.HasPrefix(message.Subject, bus.KeptRoleSubjectPrefix) {
			path = "kept_lane"
		}
		copies = append(copies, DriveMessage{EventID: message.EventID, Receiver: receiver, Path: path, At: frame.ReceivedAt})
	}
	return copies
}

// roleCopies are where undecodable_role_envelope's frame went: each copy the session that does not
// hold the role read, and each copy on the role's kept lane its holder read, within the settle
// bound. A stored message is a copy when its body names eventID as its event id, a JSON number or
// a string.
func (w *loadWorkload) roleCopies(ctx context.Context, e *EventContext, sessions *workloadSessions, role DriveRole, eventID string) (RoleCopies, error) {
	copies := RoleCopies{Session: []DriveMessage{}, KeptLane: []DriveMessage{}}
	other := strings.TrimPrefix(role.OtherSessionSubject, "notifications.agent.")
	kept := bus.KeptRoleSubject(role.Key)
	names := map[uint64]bool{}
	// scanned is the last stored message a scan has read: the next scan reads only those after it,
	// since the tracker records each message once, in stream order.
	var scanned uint64
	deadline := time.Now().Add(e.bound())
	for {
		if _, err := w.drainStream(ctx); err != nil {
			return copies, err
		}
		for _, message := range w.tracker.StoredAfter(scanned) {
			scanned = message.StreamSeq
			if message.Subject != role.OtherSessionSubject && message.Subject != kept {
				continue
			}
			raw, err := w.legacy.GetMsg(bus.Stream, message.StreamSeq, nats.Context(ctx))
			if err != nil {
				return copies, err
			}
			names[message.StreamSeq] = bytes.Contains(raw.Data, []byte(`"event_id":`+eventID)) || bytes.Contains(raw.Data, []byte(`"event_id":"`+eventID+`"`))
		}
		match := func(message StoredMessage) bool { return names[message.StreamSeq] }
		named := func(copies []DriveMessage) []DriveMessage {
			for i := range copies {
				copies[i].EventID = eventID
			}
			return copies
		}
		copies.Session = named(w.receivedCopies(sessions, other, 0, match))
		_, holder := sessions.drivenRole()
		copies.KeptLane = slices.DeleteFunc(named(w.receivedCopies(sessions, holder, 0, match)), func(m DriveMessage) bool { return m.Path != "kept_lane" })
		if len(copies.KeptLane) > 0 || !time.Now().Before(deadline) {
			return copies, nil
		}
		if err := e.sleep(ctx, 100*time.Millisecond); err != nil {
			return copies, err
		}
	}
}

// drivenRole is the step's first bound role, by name, and its holder.
func (s *workloadSessions) drivenRole() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Sorted(maps.Keys(s.roles))
	if len(names) == 0 {
		return "", ""
	}
	return names[0], s.roles[names[0]]
}

// otherSession is the first running session, by id, other than each of except, that reads its
// frames.
func (s *workloadSessions) otherSession(except ...string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first string
	for id, spec := range s.specs {
		if id != "" && !slices.Contains(except, id) && !spec.Policy.Absent && (first == "" || id < first) {
			first = id
		}
	}
	return first
}

// The waits and names of the drives that hold a request in process or fail one.
const (
	// driveMinBound is the least bound a drive's own wait takes where the run's settle bound is
	// shorter.
	driveMinBound = 30 * time.Second
	// driveRequestWait bounds one NATS request or monitor read a drive makes.
	driveRequestWait = 2 * time.Second
	// driveInProcessPause is how long after a first request its resend or replay goes out: long
	// enough for the first to be proposed at the frozen stream's leader (streamFreeze).
	driveInProcessPause = 500 * time.Millisecond
	// driveFreezeHold is how long the resends and the replay wait in process before the freeze
	// ends. It ends well inside the listener's publish bound (5 s), so each first publish is
	// stored rather than failed.
	driveFreezeHold = 2 * time.Second
	// driveExceptionPause is how long the listener's durable is paused before it delivers the
	// message whose delivery exception webhook_replay_in_process makes while the stream is frozen.
	driveExceptionPause = 2 * time.Second
	// driveRegistryWait is how long a drive's registration is given to reach the listener's
	// registry before a message for it is stored.
	driveRegistryWait = time.Second
	// driveHeldMentionHold is how long held_first_delivery_mention holds the first delivery: past
	// the minute Dispatch's WARN names (held_for).
	driveHeldMentionHold = 75 * time.Second
	// driveHandbackAckWait is the ack wait of takeover_stalled_handback's durable, after which the
	// server gives the held message to the standby that asks for it.
	driveHandbackAckWait = 3 * time.Second
	// driveHandbackFiller is the size of the publish the hold's client writes before its -NAK:
	// past what the stalled proxy reads and its window holds, so the -NAK and the bytes before it
	// stay in the client's own kernel send queue.
	driveHandbackFiller = 256 << 10
	// driveRequestUser is two_failed_requests' NATS user, whose grant publishes only under
	// driveUnansweredAPI.
	driveRequestUser = "harness-drive"
	// driveUnansweredAPI is a JetStream API prefix no server serves: the harness's own
	// subscription takes each request under it and answers none.
	driveUnansweredAPI = "$JS.envoyload.drive.API"
	// driveUnreadableMode is a payload whose targeted delivery mode the listener cannot read, so
	// its fan-out refuses the message to every session that follows its topic and publishes a
	// delivery exception for it.
	driveUnreadableMode = `{"delivery":{"mode":"envoyload-drive"}}`
)

// driveBound is the bound a drive's own wait takes: the run's settle bound, at least driveMinBound.
func driveBound(e *EventContext) time.Duration {
	return max(e.bound(), driveMinBound)
}

// driveListener is the first live listener the sessions can be assigned to, the one whose log the
// drives read (driveLogChild), with its client.
func (w *loadWorkload) driveListener() (ReplicaProcess, *listenerclient.Client, error) {
	replicas := w.liveReplicas()
	if len(replicas) == 0 {
		return ReplicaProcess{}, nil, errors.New("no live listener")
	}
	client := w.clients[replicas[0].InstanceID]
	if client == nil {
		return replicas[0], nil, fmt.Errorf("no client of listener %s", replicas[0].InstanceID)
	}
	return replicas[0], client, nil
}

// generationOf is the program and generation whose instance id is instanceID.
func (w *loadWorkload) generationOf(instanceID string) (RunProgram, RunGeneration, bool) {
	for _, program := range w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			if generation.InstanceID == instanceID {
				return program, generation, true
			}
		}
	}
	return RunProgram{}, RunGeneration{}, false
}

// onAgentSubject reports whether subject is session's own agent subject, in either spelling.
func onAgentSubject(subject, session string) bool {
	return subject == contracts.LegacyAgentSubject(session) || strings.HasPrefix(subject, "notifications.agent.") && strings.HasSuffix(subject, "."+session)
}

// driveRequest makes one HTTP request of a drive and answers it as the drive reads it: its status,
// Retry-After, and the code and error its JSON body names; a request no answer came to is
// unanswered. header is copied onto the request, whose Content-Type is JSON unless header names
// one.
func (w *loadWorkload) driveRequest(ctx context.Context, request, method, address string, header http.Header, body []byte) DriveAnswer {
	answer := DriveAnswer{Request: request, At: time.Now().UTC()}
	if u, err := url.Parse(address); err == nil {
		answer.Subject = u.Path
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	for name, values := range header {
		req.Header[name] = slices.Clone(values)
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := w.opts.HTTP.Do(req)
	answer.At = time.Now().UTC()
	if err != nil {
		answer.Error, answer.Unanswered = err.Error(), true
		return answer
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	answer.Status, answer.RetryAfter = response.StatusCode, response.Header.Get("Retry-After")
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	var fields struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &fields) == nil {
		answer.Code, answer.Error = fields.Code, fields.Error
	}
	return answer
}

// driveAsync makes request in a goroutine of its own and hands its answer over once it has one.
func driveAsync(request func() DriveAnswer) <-chan DriveAnswer {
	answer := make(chan DriveAnswer, 1)
	go func() { answer <- request() }()
	return answer
}

// monitorRead reads path of server's monitor.
func (w *loadWorkload) monitorRead(ctx context.Context, server WorkloadServer, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+server.hostPort(server.MonitorPort)+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := w.opts.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err == nil && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("GET %s of %s: HTTP %d", path, server.Name, response.StatusCode)
	}
	return raw, err
}

// connectionServer is the server that holds replica's own connection, the one named for its
// generation (programConnectionName), as each server's /connz lists it.
func (w *loadWorkload) connectionServer(ctx context.Context, replica ReplicaProcess) (WorkloadServer, error) {
	program, generation, ok := w.generationOf(replica.InstanceID)
	if !ok {
		return WorkloadServer{}, fmt.Errorf("listener %s is no generation of the run", replica.InstanceID)
	}
	name := programConnectionName(program, generation)
	for _, server := range w.opts.Servers {
		readCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		raw, err := w.monitorRead(readCtx, server, "/connz?limit=4096")
		cancel()
		if err != nil {
			return WorkloadServer{}, fmt.Errorf("read the connections of %s: %w", server.Name, err)
		}
		var connz struct {
			Connections []struct {
				Name string `json:"name"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(raw, &connz); err != nil {
			return WorkloadServer{}, fmt.Errorf("read the connections of %s: %w", server.Name, err)
		}
		for _, connection := range connz.Connections {
			if connection.Name == name {
				return server, nil
			}
		}
	}
	return WorkloadServer{}, fmt.Errorf("no server holds the connection %q", name)
}

// moveLeader asks the leader cluster reads of what to step down with server preferred
// (stepdown, request), and asks again while another server leads, until server leads or bound has
// passed.
func (w *loadWorkload) moveLeader(ctx context.Context, bound time.Duration, what, stepdown string, request []byte, server string, cluster func(context.Context) (*nats.ClusterInfo, error)) error {
	deadline := time.Now().Add(bound)
	for {
		readCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		info, err := cluster(readCtx)
		cancel()
		leader := ""
		if info != nil {
			leader = info.Leader
		}
		if err == nil && leader == server {
			return nil
		}
		if err == nil && leader != "" {
			askCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
			_, err = w.conn.RequestWithContext(askCtx, stepdown, request)
			cancel()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s is led by %q, not %s, after %s (last error: %v)", what, leader, server, bound, err)
		}
		if err := workloadSleep(ctx, 250*time.Millisecond); err != nil {
			return err
		}
	}
}

// streamFreeze holds the notification stream's writes in process: the stream, and each consumer
// freezeStream names, is led from the server the drive's listener is connected to, and every other
// server is stopped (SIGSTOP), so the leader proposes each write and no quorum takes it until
// release continues them. While it holds, nothing the drive asks may need a stopped server: it asks
// only the listener, whose connection is on the leader's server, and sleeps on the plain clock.
type streamFreeze struct {
	w       *loadWorkload
	bound   time.Duration
	stopped []string
	once    sync.Once
	err     error
}

// freezeStream moves the leader of the notification stream, and of each of consumers, to the
// server replica's own connection is on (connectionServer), runs before while every server still
// runs, and then stops every other server.
func (w *loadWorkload) freezeStream(ctx context.Context, e *EventContext, replica ReplicaProcess, consumers []string, before func(context.Context) error) (*streamFreeze, error) {
	bound := driveBound(e)
	server, err := w.connectionServer(ctx, replica)
	if err != nil {
		return nil, err
	}
	preferred := workloadRaw(map[string]any{"placement": map[string]string{"preferred": server.Name}})
	if err := w.moveLeader(ctx, bound, "stream "+bus.Stream, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, preferred, server.Name,
		func(ctx context.Context) (*nats.ClusterInfo, error) {
			info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return nil, err
			}
			return info.Cluster, nil
		}); err != nil {
		return nil, err
	}
	for _, consumer := range consumers {
		if err := w.moveLeader(ctx, bound, "consumer "+consumer, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+consumer, preferred, server.Name,
			func(ctx context.Context) (*nats.ClusterInfo, error) {
				info, err := w.legacy.ConsumerInfo(bus.Stream, consumer, nats.Context(ctx))
				if err != nil {
					return nil, err
				}
				return info.Cluster, nil
			}); err != nil {
			return nil, err
		}
	}
	if before != nil {
		if err := before(ctx); err != nil {
			return nil, err
		}
	}
	freeze := &streamFreeze{w: w, bound: bound}
	for _, other := range w.opts.Servers {
		if other.Name == server.Name {
			continue
		}
		// A stop whose answer is lost may still have stopped the server: release continues it
		// either way.
		freeze.stopped = append(freeze.stopped, other.Name)
		if _, err := w.node(ctx, other.Name, "stop"); err != nil {
			return nil, errors.Join(fmt.Errorf("stop %s: %w", other.Name, err), freeze.release(ctx))
		}
	}
	return freeze, nil
}

// release continues every server the freeze stopped and waits until the stream accepts a write
// again, once however often it is called, on a context of its own: a drive that ends early still
// leaves the cluster running.
func (f *streamFreeze) release(ctx context.Context) error {
	f.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.bound)
		defer cancel()
		for _, name := range f.stopped {
			if _, err := f.w.node(ctx, name, "continue"); err != nil {
				f.err = errors.Join(f.err, fmt.Errorf("continue %s: %w", name, err))
			}
		}
		if f.err == nil {
			f.err = workloadNodes{f.w}.WaitStreamAccepts(ctx)
		}
	})
	return f.err
}

// heldMention is held_first_delivery_mention's act. A running session that holds no role stops
// reading its frames (AnswerPolicy.Absent), so the first delivery Dispatch makes to it of an
// issue's event is held: a comment of a new issue that mentions it. Dispatch then stores a second
// comment of the same issue that mentions it, whose send waits behind that held delivery. After
// driveHeldMentionHold the session reads its frames again, and the reads are each copy it received,
// within the settle bound, of the first message stored on its agent subject since the drive began
// (the held delivery) and of each later one (the stored mention).
func (w *loadWorkload) heldMention(ctx context.Context, e *EventContext, sessions *workloadSessions) (reads HeldMentionReads, err error) {
	reads = HeldMentionReads{HeldDelivery: []DriveMessage{}, StoredMention: []DriveMessage{}}
	if w.questionURL == "" {
		return reads, errors.New("the run serves no Dispatch")
	}
	_, holder := sessions.drivenRole()
	target := sessions.otherSession(holder)
	if target == "" {
		return reads, errors.New("no running session reads its frames")
	}
	base, err := w.dispatchBase()
	if err != nil {
		return reads, err
	}
	raw, _, err := w.call(ctx, http.MethodPost, base+"/api/v1/issues", map[string]any{
		"project": workloadProject, "title": "held_first_delivery_mention " + target, "force": true,
		"spec": "# held_first_delivery_mention\n\nThe first delivery of this issue's event to " + target + " is held.\n",
	})
	if err != nil {
		return reads, fmt.Errorf("create the issue: %w", err)
	}
	var issue struct {
		Key      string `json:"key"`
		IssueKey string `json:"issue_key"`
	}
	if err := json.Unmarshal(raw, &issue); err != nil {
		return reads, fmt.Errorf("read the created issue: %w", err)
	}
	key := cmp.Or(issue.Key, issue.IssueKey)
	if key == "" {
		return reads, fmt.Errorf("the created issue names no key: %.200s", raw)
	}
	before, err := w.drainStream(ctx)
	if err != nil {
		return reads, err
	}
	targetSpec, _ := sessions.spec(target)
	policy := targetSpec.Policy
	if err := sessions.SetAnswerPolicy(target, AnswerPolicy{Absent: true}); err != nil {
		return reads, err
	}
	released := false
	defer func() {
		if !released {
			err = errors.Join(err, sessions.SetAnswerPolicy(target, policy))
		}
	}()
	comments := base + "/api/v1/issues/" + url.PathEscape(key) + "/comments"
	for _, which := range []string{"held delivery", "stored mention"} {
		if _, _, err := w.call(ctx, http.MethodPost, comments, map[string]any{"body": fmt.Sprintf("@%s held_first_delivery_mention: the %s", target, which)}); err != nil {
			return reads, fmt.Errorf("comment the %s on %s: %w", which, key, err)
		}
	}
	if err := e.sleep(ctx, driveHeldMentionHold); err != nil {
		return reads, err
	}
	released = true
	if err := sessions.SetAnswerPolicy(target, policy); err != nil {
		return reads, err
	}
	// toTarget is whether a message with an event id is on target's agent subject; the reads take
	// those stored since the drive began, after before.
	toTarget := func(message StoredMessage) bool {
		return message.EventID != "" && onAgentSubject(message.Subject, target)
	}
	deadline := time.Now().Add(e.bound())
	for {
		if _, err := w.drainStream(ctx); err != nil {
			return reads, err
		}
		// The held delivery is the first such message: the tracker records them in stream order.
		first := ""
		for _, message := range w.tracker.StoredAfter(before) {
			if toTarget(message) {
				first = message.EventID
				break
			}
		}
		reads.HeldDelivery, reads.StoredMention = []DriveMessage{}, []DriveMessage{}
		for _, received := range w.receivedCopies(sessions, target, before, toTarget) {
			if received.EventID == first {
				reads.HeldDelivery = append(reads.HeldDelivery, received)
			} else {
				reads.StoredMention = append(reads.StoredMention, received)
			}
		}
		if len(reads.HeldDelivery) > 0 && len(reads.StoredMention) > 0 || !time.Now().Before(deadline) {
			return reads, nil
		}
		if err := e.sleep(ctx, 100*time.Millisecond); err != nil {
			return reads, err
		}
	}
}

// handbackHooks are takeover_stalled_handback's steps on a durable of its own on the notification
// stream, filtered to a subject of its own. Hold creates the durable, stores one message on its
// subject, and has the hold's client, connected through the drive's proxy, fetch it. HandBack has
// that client write a publish of driveHandbackFiller bytes and then the -NAK of the held message,
// from a goroutine, since behind the stalled proxy the write does not end. TakeOver has a standby
// connected straight to NATS fetch the message once the durable's ack wait has passed, and
// acknowledge it. Reads are the deliveries the hold's client and the standby took, and each -NAK
// of the message that reached the server, which a subscription on the durable's ack subjects
// reads; Reads then closes the hold's client and deletes the durable. NATSURL is the first server's
// as the harness's admin user: the proxy relays to one server.
func (w *loadWorkload) handbackHooks(e *EventContext) HandbackDriveHooks {
	var (
		mu       sync.Mutex
		eventID  string
		durable  string
		hold     *nats.Conn
		held     jetstream.Msg
		naks     *nats.Subscription
		received HandbackReads
	)
	record := func(nak bool, receiver string) {
		mu.Lock()
		defer mu.Unlock()
		message := DriveMessage{EventID: eventID, Receiver: receiver, At: time.Now().UTC()}
		if nak {
			received.NAKs = append(received.NAKs, message)
		} else {
			received.Deliveries = append(received.Deliveries, message)
		}
	}
	finish := func(ctx context.Context) error {
		var err error
		if naks != nil {
			err = errors.Join(w.conn.FlushTimeout(5*time.Second), naks.Unsubscribe())
			naks = nil
		}
		if hold != nil {
			// Behind a stalled proxy the close's flush waits until the drive closes the proxy.
			go hold.Close()
			hold, held = nil, nil
		}
		if durable != "" {
			err = errors.Join(err, w.js.DeleteConsumer(ctx, bus.Stream, durable))
			durable = ""
		}
		return err
	}
	hooks := HandbackDriveHooks{
		Hold: func(ctx context.Context, proxy HandbackProxy) error {
			if err := finish(ctx); err != nil {
				return err
			}
			n := w.readID.Add(1)
			eventID = fmt.Sprintf("load-drive-handback-%d", n)
			durable = eventID
			name := durable
			subject := "notifications.load.drive.handback." + strconv.FormatUint(n, 10)
			mu.Lock()
			received = HandbackReads{Deliveries: []DriveMessage{}, NAKs: []DriveMessage{}}
			mu.Unlock()
			if _, err := w.js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy,
				AckWait: driveHandbackAckWait, DeliverPolicy: jetstream.DeliverAllPolicy,
			}); err != nil {
				return fmt.Errorf("create durable %s: %w", name, err)
			}
			var err error
			naks, err = w.conn.Subscribe("$JS.ACK."+bus.Stream+"."+name+".>", func(m *nats.Msg) {
				if bytes.HasPrefix(m.Data, []byte("-NAK")) {
					record(true, name)
				}
			})
			if err != nil {
				return err
			}
			if err := w.conn.FlushTimeout(5 * time.Second); err != nil {
				return err
			}
			envelope := listenerwire.Envelope{EventID: eventID, TraceID: eventID, Source: "agent", SourceEventID: eventID,
				Topic: subject, DedupeKey: eventID, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "takeover_stalled_handback"}
			if err := w.publishStored(ctx, subject, workloadRaw(envelope)); err != nil {
				return fmt.Errorf("store the held message: %w", err)
			}
			hold, err = nats.Connect(proxy.URL(), nats.Name(HarnessAdminUser), nats.CustomInboxPrefix(harnessAdminInboxPrefix),
				nats.Timeout(5*time.Second), nats.NoReconnect())
			if err != nil {
				return fmt.Errorf("connect through the proxy: %w", err)
			}
			js, err := jetstream.New(hold)
			if err != nil {
				return err
			}
			consumer, err := js.Consumer(ctx, bus.Stream, name)
			if err != nil {
				return err
			}
			batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
			if err != nil {
				return fmt.Errorf("fetch the held message through the proxy: %w", err)
			}
			for m := range batch.Messages() {
				held = m
			}
			if held == nil {
				return fmt.Errorf("the hold's client fetched no delivery of %s: %v", subject, batch.Error())
			}
			record(false, "hold")
			return nil
		},
		HandBack: func(context.Context) error {
			if hold == nil || held == nil {
				return errors.New("the hold's client holds no delivery")
			}
			conn, message := hold, held
			// The goroutine's writes end only when the drive closes the stalled proxy, so their
			// errors answer nobody: the reads say whether the -NAK reached the server. The filler
			// is no recorded publish: it fills the stalled socket, and no answer of the server
			// ends it.
			go func() {
				_ = conn.Publish("notifications.load.drive.handback.filler", bytes.Repeat([]byte("x"), driveHandbackFiller))
				_ = message.Nak()
				_ = conn.Flush()
			}()
			return nil
		},
		TakeOver: func(ctx context.Context) error {
			if durable == "" {
				return errors.New("no durable holds a message to take over")
			}
			standby, err := nats.Connect(w.natsURLs(HarnessAdminUser), nats.Name(HarnessAdminUser),
				nats.CustomInboxPrefix(harnessAdminInboxPrefix), nats.Timeout(5*time.Second))
			if err != nil {
				return err
			}
			defer standby.Close()
			js, err := jetstream.New(standby)
			if err != nil {
				return err
			}
			consumer, err := js.Consumer(ctx, bus.Stream, durable)
			if err != nil {
				return err
			}
			bound := driveBound(e)
			deadline := time.Now().Add(bound)
			for {
				batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(2*driveHandbackAckWait))
				if err != nil {
					return err
				}
				for m := range batch.Messages() {
					record(false, "standby")
					return m.Ack()
				}
				if !time.Now().Before(deadline) {
					return fmt.Errorf("the standby took no delivery of the held message within %s: %v", bound, batch.Error())
				}
			}
		},
		Reads: func(ctx context.Context) (HandbackReads, error) {
			err := finish(ctx)
			mu.Lock()
			defer mu.Unlock()
			return HandbackReads{Deliveries: slices.Clone(received.Deliveries), NAKs: slices.Clone(received.NAKs)}, err
		},
	}
	if len(w.opts.Servers) > 0 {
		hooks.NATSURL = w.natsURL(w.opts.Servers[0], HarnessAdminUser)
	}
	return hooks
}

// roleLaneHooks are role_lane_refused_revoked's steps on the grant of the NATS user of the first
// live listener, whose log the drive reads; none restarts the listener. Refuse reloads that grant
// without either role-lane subscription (the shared queue group's and the machine's), so the
// server revokes the lane's subscription and refuses each one its self-health probe sends again.
// Revoke reloads it with the role subjects also denied outright. Restore reloads the grant as it
// was before Refuse, so the probe's next subscription is accepted.
func (w *loadWorkload) roleLaneHooks() RoleLaneDriveHooks {
	var user string
	var granted AuthUserSpec
	change := func(ctx context.Context, edit func(*AuthUserSpec) error) error {
		if user == "" {
			return errors.New("the role lane was not refused")
		}
		next := w.auth.clone()
		i := slices.IndexFunc(next.Users, func(u AuthUserSpec) bool { return u.Name == user })
		if i < 0 {
			return fmt.Errorf("the authorization has no user %s", user)
		}
		if err := edit(&next.Users[i]); err != nil {
			return err
		}
		return w.applyAuth(ctx, next)
	}
	return RoleLaneDriveHooks{
		Refuse: func(ctx context.Context) error {
			replica, _, err := w.driveListener()
			if err != nil {
				return err
			}
			_, generation, ok := w.generationOf(replica.InstanceID)
			if !ok {
				return fmt.Errorf("listener %s is no generation of the run", replica.InstanceID)
			}
			found, ok := w.auth.clone().User(generation.NATSUser)
			if !ok {
				return fmt.Errorf("the authorization has no user %s", generation.NATSUser)
			}
			user, granted = found.Name, found
			return change(ctx, func(u *AuthUserSpec) error {
				kept := slices.DeleteFunc(u.Permissions.Subscribe, func(subject string) bool { return strings.HasPrefix(subject, contracts.RoleTopicPrefix) })
				if len(kept) == len(granted.Permissions.Subscribe) {
					return fmt.Errorf("user %s holds no role-lane subscription to refuse", user)
				}
				u.Permissions.Subscribe = kept
				return nil
			})
		},
		Revoke: func(ctx context.Context) error {
			return change(ctx, func(u *AuthUserSpec) error {
				if deny := contracts.RoleTopicPrefix + ">"; !slices.Contains(u.Permissions.SubscribeDeny, deny) {
					u.Permissions.SubscribeDeny = append(u.Permissions.SubscribeDeny, deny)
				}
				return nil
			})
		},
		Restore: func(ctx context.Context) error {
			return change(ctx, func(u *AuthUserSpec) error {
				u.Permissions = granted.Permissions
				return nil
			})
		},
	}
}

// twoFailedRequests is two_failed_requests' act on one NATS connection of a user of its own
// (driveRequestUser), added by a reload the first time: a key read of the interest store, which
// the user's grant refuses, and a consumer create under driveUnansweredAPI, which the harness's own
// subscription takes and never answers, sent at once and each waited on for driveRequestWait. A
// request is refused where the server's permissions violation names its subject, and unanswered
// where its wait ran out with none.
func (w *loadWorkload) twoFailedRequests(ctx context.Context) (answers []DriveAnswer, err error) {
	if _, ok := w.auth.User(driveRequestUser); !ok {
		next := w.auth.clone()
		next.Users = append(next.Users, AuthUserSpec{
			Name: driveRequestUser, Password: w.secret, Account: AccountENVOY, Program: ProgramHarness, InboxPrefix: defaultInboxPrefix,
			Permissions: natsgrant.Permissions{Publish: []string{driveUnansweredAPI + ".>"}, Subscribe: []string{authInboxes}},
		})
		if err := w.applyAuth(ctx, next); err != nil {
			return nil, fmt.Errorf("add user %s: %w", driveRequestUser, err)
		}
	}
	silent, err := w.conn.Subscribe(driveUnansweredAPI+".>", func(*nats.Msg) {})
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, silent.Unsubscribe()) }()
	if err := w.conn.FlushTimeout(5 * time.Second); err != nil {
		return nil, err
	}
	var mu sync.Mutex
	var refusals []string
	var conn *nats.Conn
	deadline := time.Now().Add(5 * driveRequestWait)
	for {
		conn, err = nats.Connect(w.conn.ConnectedUrl(), nats.UserInfo(driveRequestUser, w.secret), nats.Name("harness-drive two_failed_requests"),
			nats.Timeout(driveRequestWait), nats.NoReconnect(), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				mu.Lock()
				refusals = append(refusals, err.Error())
				mu.Unlock()
			}))
		if err == nil {
			break
		}
		// The reload that added the user reaches each server on its own: a server it has not
		// reached yet refuses the connect.
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("connect as %s: %w", driveRequestUser, err)
		}
		if err := workloadSleep(ctx, 100*time.Millisecond); err != nil {
			return nil, err
		}
	}
	defer conn.Close()
	requests := []struct {
		request, subject string
		data             []byte
	}{
		{"key_read", "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + driveInterestSession, nil},
		{"consumer_create", driveUnansweredAPI + ".CONSUMER.CREATE." + bus.Stream + ".load-drive-two-failed",
			workloadRaw(map[string]any{"stream_name": bus.Stream, "config": map[string]any{"durable_name": "load-drive-two-failed", "ack_policy": "explicit"}})},
	}
	answers = make([]DriveAnswer, len(requests))
	errs := make([]error, len(requests))
	var wg sync.WaitGroup
	for i, r := range requests {
		wg.Go(func() {
			requestCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
			defer cancel()
			answers[i] = DriveAnswer{Request: r.request, Subject: r.subject, At: time.Now().UTC()}
			_, errs[i] = conn.RequestWithContext(requestCtx, r.subject, r.data)
		})
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for i := range answers {
		for _, refusal := range refusals {
			if strings.Contains(refusal, `"`+answers[i].Subject+`"`) {
				answers[i].Error = refusal
			}
		}
		if answers[i].Error == "" && errs[i] != nil {
			answers[i].Error = errs[i].Error()
			answers[i].Unanswered = errors.Is(errs[i], context.DeadlineExceeded) || errors.Is(errs[i], nats.ErrTimeout)
		}
	}
	return answers, nil
}

// resendInProcess is resend_in_process' act. With the notification stream frozen (freezeStream),
// the first live listener takes a team publish and a captured publish, each under an idempotency
// key of its own, and driveInProcessPause later the same two again, while each first publish is
// proposed and not stored. driveFreezeHold later the freeze ends, so each first publish is stored
// and each resend is answered; the answers are the resends'.
func (w *loadWorkload) resendInProcess(ctx context.Context, e *EventContext) ([]DriveAnswer, error) {
	replica, client, err := w.driveListener()
	if err != nil {
		return nil, err
	}
	n := w.readID.Add(1)
	publishes := []struct{ request, topic string }{
		{"team_publish", fmt.Sprintf("notifications.team.load-drive-resend-%d", n)},
		{"captured_publish", fmt.Sprintf("notifications.load.drive.resend.%d", n)},
	}
	bodies := make([][]byte, len(publishes))
	for i, publish := range publishes {
		bodies[i], err = json.Marshal(listenerwire.PublishRequest{
			MessageBody: listenerwire.MessageBody{Source: "agent", Message: "resend_in_process " + publish.request, IdempotencyKey: fmt.Sprintf("load-drive-resend-%d-%d", n, i)},
			Topic:       publish.topic,
		})
		if err != nil {
			return nil, err
		}
	}
	freeze, err := w.freezeStream(ctx, e, replica, nil, nil)
	if err != nil {
		return nil, err
	}
	address := client.URL + "/v1/messages/publish"
	send := func(i int, request string) <-chan DriveAnswer {
		return driveAsync(func() DriveAnswer {
			answer := w.driveRequest(ctx, request, http.MethodPost, address, nil, bodies[i])
			answer.Subject = publishes[i].topic
			return answer
		})
	}
	firsts := make([]<-chan DriveAnswer, len(publishes))
	for i, publish := range publishes {
		firsts[i] = send(i, publish.request)
	}
	var resends []<-chan DriveAnswer
	pauseErr := workloadSleep(ctx, driveInProcessPause)
	if pauseErr == nil {
		for i, publish := range publishes {
			resends = append(resends, send(i, publish.request+"_resend"))
		}
		pauseErr = workloadSleep(ctx, driveFreezeHold)
	}
	err = errors.Join(pauseErr, freeze.release(ctx))
	for _, first := range firsts {
		<-first
	}
	answers := make([]DriveAnswer, 0, len(resends))
	for _, resend := range resends {
		answers = append(answers, <-resend)
	}
	return answers, err
}

// webhookReplayInProcess is webhook_replay_in_process' act. It registers a session of its own on
// the first live listener, following a team topic, and pauses the listener's durable for
// driveExceptionPause, then stores a message on that topic whose delivery mode the listener cannot
// read (driveUnreadableMode) and freezes the notification stream (freezeStream), so the durable
// delivers the message while the stream is frozen and the delivery exception the fan-out publishes
// for it is in process. Meanwhile it sends a GitHub delivery signed with the run's own secret, and
// driveInProcessPause later the same delivery again, while the first one's publish is in process.
// driveFreezeHold later the freeze ends. The answers are the delivery's, its replay's, and the
// store of the message whose exception was made in process.
func (w *loadWorkload) webhookReplayInProcess(ctx context.Context, e *EventContext) (answers []DriveAnswer, err error) {
	replica, client, err := w.driveListener()
	if err != nil {
		return nil, err
	}
	n := w.readID.Add(1)
	topic := fmt.Sprintf("notifications.team.load-drive-exception-%d", n)
	session := fmt.Sprintf("load-drive-exception-%d", n)
	// The session ends as a client's stop does, with its session's delete naming the client
	// instance its registration named; it holds no role to hand back.
	instance := session + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := client.Subscribe(ctx, listenerwire.SubscribeRequest{
		SessionID: session, Dir: "/work/" + session, Title: "load " + session,
		Topics: []string{topic}, SelfSubscribed: true, Capabilities: []string{},
		ClientInstanceID: instance,
	}); err != nil {
		return nil, fmt.Errorf("register %s on %s: %w", session, topic, err)
	}
	defer func() {
		_, deleteErr := client.DeleteSession(context.WithoutCancel(ctx), session, instance)
		err = errors.Join(err, deleteErr)
	}()
	if err := e.sleep(ctx, driveRegistryWait); err != nil {
		return nil, err
	}
	durable := bus.ListenerDurable(replica.MachineID)
	exception := DriveAnswer{Request: "delivery_exception", Subject: topic}
	freeze, err := w.freezeStream(ctx, e, replica, []string{durable}, func(ctx context.Context) error {
		pauseCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		defer cancel()
		until := time.Now().Add(driveExceptionPause).UTC().Format(time.RFC3339Nano)
		reply, err := w.conn.RequestWithContext(pauseCtx, "$JS.API.CONSUMER.PAUSE."+bus.Stream+"."+durable, workloadRaw(map[string]string{"pause_until": until}))
		if err != nil {
			return fmt.Errorf("pause %s: %w", durable, err)
		}
		var paused struct {
			Error *struct {
				Description string `json:"description"`
			} `json:"error"`
		}
		if json.Unmarshal(reply.Data, &paused) == nil && paused.Error != nil {
			return fmt.Errorf("pause %s: %s", durable, paused.Error.Description)
		}
		id := fmt.Sprintf("load-drive-exception-%d", n)
		envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id, Topic: topic, DedupeKey: id,
			IssuedAt: time.Now().UnixMilli(), PayloadSummary: "webhook_replay_in_process delivery exception", Payload: driveUnreadableMode}
		exception.At = time.Now().UTC()
		if err := w.publishStored(ctx, topic, workloadRaw(envelope)); err != nil {
			return fmt.Errorf("store the message whose delivery exception is made in process: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	hook := ProfileWebhook{Route: "github", Event: "workflow_run"}
	at := time.Now().UTC()
	seq := w.readID.Add(1)
	id := fmt.Sprintf("load-drive-%d", seq)
	raw, err := webhookPayload(hook, id, seq, at)
	if err != nil {
		return nil, errors.Join(err, freeze.release(ctx))
	}
	header := w.webhookHeader(hook, id, raw, at)
	address := client.URL + "/webhook/" + hook.Route
	first := driveAsync(func() DriveAnswer {
		return w.driveRequest(ctx, "webhook_delivery", http.MethodPost, address, header, raw)
	})
	var replay *DriveAnswer
	pauseErr := workloadSleep(ctx, driveInProcessPause)
	if pauseErr == nil {
		answer := w.driveRequest(ctx, "webhook_replay", http.MethodPost, address, header, raw)
		replay = &answer
		pauseErr = workloadSleep(ctx, driveFreezeHold)
	}
	err = errors.Join(pauseErr, freeze.release(ctx))
	answers = []DriveAnswer{<-first}
	if replay != nil {
		answers = append(answers, *replay)
	}
	return append(answers, exception), err
}

// DriverMoment is a moment of a load run at which the run's driver runs its observers' hooks
// (LoadDriver.On). The constants below are the moments, in the order a run reaches them.
type DriverMoment string

const (
	// MomentServersServe is once the NATS servers serve and the notification stream and the
	// buckets a listener copies are made, with the broker stand-in, Postgres and the audit run's
	// quiet point started, before any program generation starts.
	MomentServersServe DriverMoment = "servers_serve"
	// MomentFirstGenerationsReady is once every first generation answers: the first generation of
	// each listener and of Dispatch is ready, the setup hooks and the route probe ran, and the
	// probe's first generation is ready; before the rule evaluator's start, Dispatch's seed and any
	// session.
	MomentFirstGenerationsReady DriverMoment = "first_generations_ready"
	// MomentPhaseStart is at each phase's start, before its first step stops or starts a session or
	// offers load. Its view names the phase (DriverView.Phase).
	MomentPhaseStart DriverMoment = "phase_start"
	// MomentProducersStopped is once the last phase's producers stopped: its last step's schedule
	// ended and that step settled (DriverView.Settle).
	MomentProducersStopped DriverMoment = "producers_stopped"
	// MomentBeforeEndStop is before the end stop, with every program generation, the rule
	// evaluator and the run's sessions still running. The run records its workload cut once these
	// hooks return, and run_end_stop comes after it.
	MomentBeforeEndStop DriverMoment = "before_end_stop"
	// MomentProgramsStopped keeps shutdown acknowledgements observable until every measured
	// process has its Wait result, output EOFs and spool flush, including after a workload error.
	// Every cleanup hook runs even if another fails; the observer connections close afterward.
	MomentProgramsStopped DriverMoment = "programs_stopped"
)

// driverMoments are the moments a hook may be registered at.
var driverMoments = []DriverMoment{MomentServersServe, MomentFirstGenerationsReady, MomentPhaseStart, MomentProducersStopped, MomentBeforeEndStop, MomentProgramsStopped}

// DriverHook runs synchronously at one driver moment. Its error names the observer and moment in
// the run's failure. Normal moments stop at the first failure; MomentProgramsStopped instead lets
// every hook release its resources before the shared observer connection closes.
// A hook may keep v and use it from goroutines of its own until the run ends.
type DriverHook func(ctx context.Context, v *DriverView) error

// LoadDriver is the handle a load run's observers take on its driver (ObserverContext.Driver). An
// observer registers its hooks in Prepare (On); at each moment the run reaches, the driver runs them
// with a view of the run (DriverView). Apart from the settle the run makes anyway, the driver-held
// parts of the reader cases (DriverView.ReaderCases), a listener NATS interposition
// (InterposeListenerNATS) and the operation clients' users (DriverView.OperationClient), nothing it
// gives changes the run's offered load, its events or its faults. A run whose observers are core
// alone runs no hook.
type LoadDriver struct {
	// watched is whether the run selects an observer other than core: only such a run makes the
	// observer user (NewObserverUser) and keeps its settle for the observers.
	watched bool
	// readerCases is whether a check of the run holds a reader case (readerCaseRun).
	readerCases bool
	// variant is the run's variant, whose gauge_binding_expiry alone takes a listener NATS
	// interposition (InterposeListenerNATS).
	variant string
	// operationClients is whether the run declares an operation user for each listener generation
	// (operationUser): it selects an observer other than core, its checks hold
	// operationClientCheck and its listener build is the observation build (observationBuildTag).
	operationClients bool
	// settled closes once settle holds the run's last settle (publishSettle); ended closes once the
	// run's workload has ended (end).
	settled chan struct{}
	settle  DriverSettle
	ended   chan struct{}

	// mu guards what follows. preparing is the observer whose Prepare runs, "" outside Prepare;
	// refusals are that observer's refused registrations; late the registrations refused outside
	// Prepare that no moment has reported; hooks every registered hook, in the run's observer order
	// and then each observer's registration order; interposer the run's listener NATS interposition,
	// nil for none, and interposedBy the observer that registered it.
	mu           sync.Mutex
	preparing    string
	refusals     []error
	late         []error
	hooks        []driverHook
	interposer   ListenerNATSInterposer
	interposedBy string
}

// driverHook is one registered hook: its observer, its moment and its function.
type driverHook struct {
	observer string
	moment   DriverMoment
	hook     DriverHook
}

// operationClientCheck is the check whose runs of the listener's observation build declare an
// operation user for each listener generation (DriverView.OperationClient).
const operationClientCheck = "h-v-traffic"

// newLoadDriver is the driver of eff, a run of executor load, which no observer has prepared on.
func newLoadDriver(eff *EffectiveRun) *LoadDriver {
	observationListener := slices.ContainsFunc(eff.Builds, func(b BuildSpec) bool {
		return b.Program == programListener && slices.Contains(b.Tags, observationBuildTag)
	})
	return &LoadDriver{
		watched:          eff.watched(),
		readerCases:      readerCaseRun(eff.Run.Checks),
		variant:          eff.Run.Variant,
		operationClients: eff.watched() && slices.Contains(eff.Run.Checks, operationClientCheck) && observationListener,
		settled:          make(chan struct{}),
		ended:            make(chan struct{}),
	}
}

// On registers hook at moment m for the observer whose Prepare runs. The run runs it each time it
// reaches m: once at each moment, and at each phase's start for MomentPhaseStart, after the hooks of
// the observers before that observer in the run's observer order and the observer's own hooks at m
// registered before it. A moment that is none of the DriverMoment constants, or a nil hook, fails
// the observer's Prepare, naming why. A hook registered outside Prepare is refused, and the run fails
// at its next moment, or at its end, naming why.
func (d *LoadDriver) On(m DriverMoment, hook DriverHook) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.preparing == "":
		d.late = append(d.late, fmt.Errorf("a driver hook at %s was registered outside an observer's Prepare, and is refused", m))
	case !slices.Contains(driverMoments, m):
		d.refusals = append(d.refusals, fmt.Errorf("the driver hook at %q is refused: it is no moment of the driver", m))
	case hook == nil:
		d.refusals = append(d.refusals, fmt.Errorf("the driver hook at %s is refused: it has no function", m))
	default:
		d.hooks = append(d.hooks, driverHook{observer: d.preparing, moment: m, hook: hook})
	}
}

// ListenerNATSInterposer is an observer's interposition in the NATS path of a run's listeners
// (LoadDriver.InterposeListenerNATS). The run calls it before it starts each listener generation g,
// whose process has not started (g.StartedAt is zero and g.Spool nil), with natsURL, one NATS URL
// that carries g's NATS user and its password, and starts g with the answer as its NATS_URLS and
// ENVOY_NATS_URLS: one NATS URL that carries those credentials, such as a relay's to natsURL's
// server. An error, or an answer that is no NATS URL with a host, keeps g from starting.
type ListenerNATSInterposer func(ctx context.Context, g DriverGeneration, natsURL string) (string, error)

// InterposeListenerNATS registers f, for the observer whose Prepare runs, as the run's interposition
// in the NATS path of each of its listener generations, the first and every later one, the edge's
// among them: the run calls f before each start, with natsURL at the run's observer server, which no
// event stops, and the generation's entry of the program map names the answer, its user and
// password left out, as interposed_nats_url. A generation whose call fails is not started, and the
// run fails, naming the generation. A run takes one interposition, and only a run of variant
// gauge_binding_expiry takes it: a second one, a nil f, and one in a run of any other variant fail
// the observer's Prepare, naming why; one registered outside Prepare is refused, and the run fails
// at its next moment, or at its end, naming why. Every other run starts its listeners with the
// run's servers as their NATS addresses.
func (d *LoadDriver) InterposeListenerNATS(f ListenerNATSInterposer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.preparing == "":
		d.late = append(d.late, errors.New("a listener NATS interposition was registered outside an observer's Prepare, and is refused"))
	case d.variant != VariantGaugeBindingExpiry:
		d.refusals = append(d.refusals, fmt.Errorf("the listener NATS interposition is refused: only a run of variant %s takes one, and this run's is %q", VariantGaugeBindingExpiry, d.variant))
	case f == nil:
		d.refusals = append(d.refusals, errors.New("the listener NATS interposition is refused: it has no function"))
	case d.interposer != nil:
		d.refusals = append(d.refusals, fmt.Errorf("the listener NATS interposition is refused: observer %s registered the run's one already", d.interposedBy))
	default:
		d.interposer, d.interposedBy = f, d.preparing
	}
}

// interposition is the run's listener NATS interposition and the observer that registered it, nil
// for none and for a nil driver.
func (d *LoadDriver) interposition() (string, ListenerNATSInterposer) {
	if d == nil {
		return "", nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.interposedBy, d.interposer
}

// prepare marks observer's Prepare as running: On registers its hooks. It is nothing on a nil
// driver, a run of another executor.
func (d *LoadDriver) prepare(observer string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.preparing, d.refusals = observer, nil
}

// prepared ends the Prepare that prepare began and answers each registration it refused.
func (d *LoadDriver) prepared() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := errors.Join(d.refusals...)
	d.preparing, d.refusals = "", nil
	return err
}

// observed is whether d's run selects an observer other than core; false for a nil driver.
func (d *LoadDriver) observed() bool {
	return d != nil && d.watched
}

// declaresOperationUsers is whether d's run declares an operation user for each listener
// generation (LoadDriver.operationClients); false for a nil driver.
func (d *LoadDriver) declaresOperationUsers() bool {
	return d != nil && d.operationClients
}

// end marks the run's workload as ended, so a wait for the settle answers at once, and answers each
// refusal of a hook registered outside Prepare that no moment reported.
func (d *LoadDriver) end() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-d.ended:
	default:
		close(d.ended)
	}
	return d.takeLate()
}

// takeLate is the refusals of the hooks registered outside Prepare that no moment or end reported
// yet, as one load workload error, nil where there is none; it forgets them. d.mu is held.
func (d *LoadDriver) takeLate() error {
	err := errors.Join(d.late...)
	d.late = nil
	if err != nil {
		return fmt.Errorf("load workload: %w", err)
	}
	return nil
}

// due is each hook registered at m, in the order the run runs them, and takeLate's refusals.
func (d *LoadDriver) due(m DriverMoment) ([]driverHook, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var hooks []driverHook
	for _, h := range d.hooks {
		if h.moment == m {
			hooks = append(hooks, h)
		}
	}
	return hooks, d.takeLate()
}

// awaitSettle waits until the run kept its last settle (publishSettle) and answers it, a copy; it
// fails where the run's workload ended first or ctx ends. A settle already kept wins over both.
func (d *LoadDriver) awaitSettle(ctx context.Context) (DriverSettle, error) {
	select {
	case <-d.settled:
	case <-d.ended:
	case <-ctx.Done():
	}
	select {
	case <-d.settled:
		return d.settle.clone(), nil
	default:
	}
	if err := ctx.Err(); err != nil {
		return DriverSettle{}, err
	}
	return DriverSettle{}, errors.New("driver: the run's workload ended before its last phase's producers stopped and it settled")
}

// driver is the run's driver, nil for a workload made without one.
func (w *loadWorkload) driver() *LoadDriver {
	if w.oc == nil {
		return nil
	}
	return w.oc.Driver
}

// driverHooksRecord is the value of a driver_hooks line: one moment's hooks, the phase whose start
// it is, null at every other moment, when the first started and the last ended, and each hook's
// observer, times and error, null where it passed. A moment with no hook writes no line.
type driverHooksRecord struct {
	Moment    DriverMoment    `json:"moment"`
	Phase     *string         `json:"phase"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
	Hooks     []driverHookRun `json:"hooks"`
}

// driverHookRun is one hook of a driver_hooks line.
type driverHookRun struct {
	Observer  string    `json:"observer"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Error     *string   `json:"error"`
}

// moment runs the hooks of m on the run's goroutine and writes a driver_hooks line of them; phase
// names the phase whose start m is, empty at every other moment. It is for the moments the run
// reaches before its end: MomentProgramsStopped comes once the recorder takes no event part, so
// the shutdown evidence keeps its record as an artifact instead (shutdownEvidence).
func (w *loadWorkload) moment(ctx context.Context, m DriverMoment, phase string) error {
	record, err := w.runDriverHooks(ctx, m, phase)
	if record == nil {
		return err
	}
	return errors.Join(err, w.emit(ctx, "driver_hooks", record))
}

// runDriverHooks runs the hooks of m in their order, each with a view of its own, and answers their
// record, nil for a run with no driver or no hook at m. A hook registered outside Prepare fails the
// moment before any hook runs, and the first hook that fails ends it, with an error that names its
// observer and m. MomentProgramsStopped runs every hook whatever failed before it and joins their
// errors, since a hook that never runs leaves its taps and readers on a connection about to close.
func (w *loadWorkload) runDriverHooks(ctx context.Context, m DriverMoment, phase string) (*driverHooksRecord, error) {
	d := w.driver()
	if d == nil {
		return nil, nil
	}
	hooks, err := d.due(m)
	if len(hooks) == 0 || (err != nil && m != MomentProgramsStopped) {
		return nil, err
	}
	at := string(m)
	record := driverHooksRecord{Moment: m, StartedAt: time.Now().UTC(), Hooks: []driverHookRun{}}
	if phase != "" {
		record.Phase, at = &phase, fmt.Sprintf("%s of phase %s", m, phase)
	}
	for _, h := range hooks {
		run := driverHookRun{Observer: h.observer, StartedAt: time.Now().UTC()}
		hookErr := h.hook(ctx, &DriverView{Moment: m, Phase: phase, w: w})
		run.EndedAt = time.Now().UTC()
		if hookErr != nil {
			run.Error = new(hookErr.Error())
			err = errors.Join(err, fmt.Errorf("load workload: observer %s: driver hook at %s: %w", h.observer, at, hookErr))
		}
		record.Hooks = append(record.Hooks, run)
		if err != nil && m != MomentProgramsStopped {
			break
		}
	}
	record.EndedAt = time.Now().UTC()
	return &record, err
}

// DriverView is a load run as an observer's hook sees it at one moment (LoadDriver.On): the
// moment, the phase whose start it is, and reads of the running driver. A hook may keep its view
// and call it from goroutines of its own until the run ends; each read answers a copy that shares
// nothing the run changes.
type DriverView struct {
	// Moment is the moment whose hook got the view.
	Moment DriverMoment
	// Phase is the phase whose start MomentPhaseStart is, empty at every other moment.
	Phase string

	w *loadWorkload
}

// ObserverIdentity identifies a harness connection without its credentials.
type ObserverIdentity struct {
	User           string
	Account        string
	InboxPrefix    string
	ConnectionName string
}

// ObserverIdentity is the identity of the run's observer connection (DriverView.ObserverConn).
func (v *DriverView) ObserverIdentity() ObserverIdentity {
	return ObserverIdentity{User: HarnessObserverUser, Account: AccountENVOY, InboxPrefix: observerInboxPrefix, ConnectionName: HarnessObserverUser}
}

// HarnessIdentities includes requesters that can close before a monitor samples their connections.
func (v *DriverView) HarnessIdentities() []ObserverIdentity {
	return []ObserverIdentity{
		v.ObserverIdentity(),
		{User: HarnessAdminUser, Account: AccountENVOY, InboxPrefix: harnessAdminInboxPrefix, ConnectionName: HarnessAdminUser},
		{User: HarnessUser, Account: AccountENVOY, InboxPrefix: harnessCensusInboxPrefix, ConnectionName: HarnessUser},
	}
}

// ObserverConn is the run's observer connection, as HarnessObserverUser to the run's servers with
// its own inbox prefix (NewObserverUser holds its grant): opened at the first call, answered again
// at each later one, and closed after MomentProgramsStopped, before the audit's drain in an audit
// run. Opening it adds its entry to the program map. An observer subscribes on it and sends its own
// reads of the JetStream API; it never closes it.
func (v *DriverView) ObserverConn(ctx context.Context) (*nats.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v.w.observerConn()
}

// observerConn opens the run's observer connection once, records it in the program map, and
// answers it; it refuses once the run closed it (closeObserver).
func (w *loadWorkload) observerConn() (*nats.Conn, error) {
	if !w.driver().observed() {
		return nil, errors.New("driver view: the run selects no observer other than core, so it has no observer user")
	}
	w.observerMu.Lock()
	defer w.observerMu.Unlock()
	switch {
	case w.observerClosed:
		return nil, errors.New("driver view: the run's observer connection is closed: the run has ended")
	case w.observer != nil:
		return w.observer, nil
	}
	started := time.Now().UTC()
	conn, err := nats.Connect(w.natsURLs(HarnessObserverUser), nats.Name(HarnessObserverUser),
		nats.CustomInboxPrefix(observerInboxPrefix), nats.Timeout(5*time.Second))
	if err != nil {
		return nil, fmt.Errorf("driver view: connect as %s: %w", HarnessObserverUser, err)
	}
	entry := map[string]any{
		"program": ProgramObserver, "mode": nil, "measured": false, "instance_id": HarnessObserverUser, "machine_id": nil,
		"address": nil, "inbox_prefix": observerInboxPrefix, "nats_user": HarnessObserverUser, "account": AccountENVOY,
		"pid": os.Getpid(), "started_at": started, "ended_at": nil, "build": nil, "r7_process_id": nil,
		"connection_names": []string{HarnessObserverUser},
	}
	w.recordMu.Lock()
	w.programs = append(w.programs, entry)
	w.recordMu.Unlock()
	w.observer, w.observerEntry = conn, entry
	return conn, nil
}

// closeObserver closes the run's observer connection, where an observer opened it, and records its
// end in its entry of the program map; no observer opens it again. A second call does nothing.
func (w *loadWorkload) closeObserver() {
	w.observerMu.Lock()
	defer w.observerMu.Unlock()
	if w.observerClosed {
		return
	}
	w.observerClosed = true
	if w.observer == nil {
		return
	}
	w.observer.Close()
	w.recordMu.Lock()
	w.observerEntry["ended_at"] = time.Now().UTC()
	w.recordMu.Unlock()
}

// Servers is the name of each NATS server of the run, in the run's order.
func (v *DriverView) Servers() []string {
	names := make([]string, 0, len(v.w.opts.Servers))
	for _, server := range v.w.opts.Servers {
		names = append(names, server.Name)
	}
	return names
}

// connzPageLimit is how many connections a page of DriverView.Connz asks for where the runtime
// options name no other number: the monitor's own default page.
const connzPageLimit = 1024

// Connz is every page of server's /connz?subs=1&auth=true, each as the monitor answered it, read
// from offset 0 on: each next page starts at the offset after the last one's connections, until the
// pages hold as many connections as the last page says the server holds. A page that holds no
// connection while some remain, or that does not read, is an error, with the pages before it.
func (v *DriverView) Connz(ctx context.Context, server string) ([]json.RawMessage, error) {
	node, err := v.w.server(server)
	if err != nil {
		return nil, err
	}
	limit := cmp.Or(v.w.opts.ConnzPageLimit, connzPageLimit)
	pages := []json.RawMessage{}
	for offset := 0; ; {
		raw, err := v.w.monitorRead(ctx, node, fmt.Sprintf("/connz?subs=1&auth=true&offset=%d&limit=%d", offset, limit))
		if err != nil {
			return pages, fmt.Errorf("driver view: %s /connz at offset %d: %w", server, offset, err)
		}
		var page struct {
			Total       int `json:"total"`
			Offset      int `json:"offset"`
			Connections int `json:"num_connections"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return pages, fmt.Errorf("driver view: %s /connz at offset %d: %w", server, offset, err)
		}
		pages = append(pages, raw)
		offset = page.Offset + page.Connections
		switch {
		case offset >= page.Total:
			return pages, nil
		case page.Connections == 0:
			return pages, fmt.Errorf("driver view: %s /connz at offset %d holds no connection while it counts %d", server, page.Offset, page.Total)
		}
	}
}

// Varz is server's /varz as its monitor answered it.
func (v *DriverView) Varz(ctx context.Context, server string) (json.RawMessage, error) {
	node, err := v.w.server(server)
	if err != nil {
		return nil, err
	}
	raw, err := v.w.monitorRead(ctx, node, "/varz")
	if err != nil {
		return nil, fmt.Errorf("driver view: %s /varz: %w", server, err)
	}
	return raw, nil
}

// ServerLog is one NATS server's log as the server wrote it up to a read: the server, its log file
// (WorkloadServer.LogFile), when the read was, and its whole lines, each ending in a newline. A line
// the server was still writing at the read is left out, so no line is ever cut.
type ServerLog struct {
	Server string
	File   string
	ReadAt time.Time
	Lines  []byte
}

// ServerLogs reads each NATS server's log now, in the run's order, while the servers run: from a
// hook, the last at MomentBeforeEndStop, or from an observer's goroutine through the
// finalization, since the run stops no server. A server whose log the run cannot read
// (WorkloadServer.LogFile is empty) and a log that does not read are errors, with the logs before.
func (v *DriverView) ServerLogs(ctx context.Context) ([]ServerLog, error) {
	logs := make([]ServerLog, 0, len(v.w.opts.Servers))
	for _, server := range v.w.opts.Servers {
		if err := ctx.Err(); err != nil {
			return logs, err
		}
		if server.LogFile == "" {
			return logs, fmt.Errorf("driver view: the run reads no log of %s", server.Name)
		}
		data, err := os.ReadFile(server.LogFile)
		if err != nil {
			return logs, fmt.Errorf("driver view: the log of %s: %w", server.Name, err)
		}
		logs = append(logs, ServerLog{Server: server.Name, File: server.LogFile, ReadAt: time.Now().UTC(), Lines: data[:bytes.LastIndexByte(data, '\n')+1]})
	}
	return logs, nil
}

// ResultsFolder is the reader of the run's own results folder, results/<results_folder>/envoy-harness/
// of the bucket the attempt writes to: it lists the folder's runs and reads a run's newest attempt's
// results.json and API proof (ResultsFolder), and it writes, deletes and reaches nothing else. It
// fails where the attempt's store reads no bucket or the run names no results folder.
func (v *DriverView) ResultsFolder() (*ResultsFolder, error) {
	store, ok := v.w.oc.Recorder.Store.(bucketReader)
	if !ok {
		return nil, errors.New("driver view: the attempt's store reads no bucket")
	}
	return NewResultsFolder(store.bucketRoot(), v.w.oc.Run.Run.ResultsFolder)
}

// server is the run's server named name.
func (w *loadWorkload) server(name string) (WorkloadServer, error) {
	i := slices.IndexFunc(w.opts.Servers, func(s WorkloadServer) bool { return s.Name == name })
	if i < 0 {
		return WorkloadServer{}, fmt.Errorf("driver view: %s is no server of the run", name)
	}
	return w.opts.Servers[i], nil
}

// DriverGeneration is one program generation of the run whose process runs: its program, instance
// id, machine id (empty for Dispatch and the probe), whether it is the edge listener, its address,
// where its /metrics answers, its inbox prefix and NATS user, when its process started, and its
// process's output spool, as ProbeGeneration.Spool is the probe's: its stdout and stderr, which
// ProcessSpool.Snapshot reads while the process runs.
type DriverGeneration struct {
	Program     string
	InstanceID  string
	MachineID   string
	Edge        bool
	Address     string
	InboxPrefix string
	NATSUser    string
	StartedAt   time.Time
	Spool       *ProcessSpool
}

// Generations is each program generation whose process runs now, in the run file's order.
func (v *DriverView) Generations() []DriverGeneration {
	w := v.w
	running := []DriverGeneration{}
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	for _, program := range w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			child := w.children[generation.InstanceID]
			if child == nil {
				continue
			}
			select {
			case <-child.Done():
				continue
			default:
			}
			running = append(running, DriverGeneration{Program: program.Program, InstanceID: generation.InstanceID, MachineID: program.MachineID,
				Edge: program.Edge, Address: generation.Address, InboxPrefix: generation.InboxPrefix, NATSUser: generation.NATSUser,
				StartedAt: child.Output().StartedAt, Spool: child})
		}
	}
	return running
}

// Metrics is the raw body of GET /metrics of the running generation instanceID, read now with the
// bearer the run's programs admit. An answer other than 200, an empty body, and a body that ends
// before its whole length are errors, never a partial read.
func (v *DriverView) Metrics(ctx context.Context, instanceID string) ([]byte, error) {
	generation, running := v.w.runningGeneration(instanceID)
	if !running {
		return nil, fmt.Errorf("driver view: %s is no running generation of the run", instanceID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+generation.Address+metricsPath, nil)
	if err != nil {
		return nil, err
	}
	response, err := v.w.opts.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("driver view: GET /metrics of %s: %w", instanceID, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	switch {
	case err != nil:
		return nil, fmt.Errorf("driver view: the /metrics of %s ended before its whole body: %w", instanceID, err)
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("driver view: GET /metrics of %s answered %d", instanceID, response.StatusCode)
	case len(body) == 0:
		return nil, fmt.Errorf("driver view: GET /metrics of %s answered an empty body", instanceID)
	case response.ContentLength >= 0 && int64(len(body)) != response.ContentLength:
		return nil, fmt.Errorf("driver view: the /metrics of %s holds %d bytes of its %d", instanceID, len(body), response.ContentLength)
	}
	return body, nil
}

// runningGeneration is the run file's generation instanceID, and whether its process runs now.
func (w *loadWorkload) runningGeneration(instanceID string) (RunGeneration, bool) {
	_, generation, ok := w.generationOf(instanceID)
	w.sampleMu.Lock()
	child := w.children[instanceID]
	w.sampleMu.Unlock()
	if !ok || child == nil {
		return generation, false
	}
	select {
	case <-child.Done():
		return generation, false
	default:
		return generation, true
	}
}

// OperationClient is what a listener generation's observation build takes, on its control route
// POST /test/jsapi, to open its second client (bus.NewAPIObservationClient's url, prefix and seed):
// URL, the run's observer server, which no event stops, with the generation's operation user and
// its password, the one URL the route dials; Seed, empty, since that user signs in with the password
// URL carries; and InboxPrefix, the operation user's own. NATSUser is that user, by which a server's
// /connz (authorized_user) and the generation's entry of the program map (operation_client) name
// the client's connection.
type OperationClient struct {
	URL         string
	Seed        string
	InboxPrefix string
	NATSUser    string
}

// OperationIdentity omits the credentials of an OperationClient so taps can register it at startup.
type OperationIdentity struct {
	NATSUser    string
	InboxPrefix string
}

// OperationIdentities lets request taps register future generations before their first request,
// without exposing the credentials that OperationClient gives a running generation.
func (v *DriverView) OperationIdentities() map[string]OperationIdentity {
	identities := make(map[string]OperationIdentity, len(v.w.operationUsers))
	for instance, user := range v.w.operationUsers {
		identities[instance] = OperationIdentity{NATSUser: user.Name, InboxPrefix: user.InboxPrefix}
	}
	return identities
}

// OperationClient is the operation client of the running listener generation instanceID, given
// only in a run that selects an observer other than core, whose checks hold h-v-traffic and whose
// listener build is the observation build (envoy_observation_test). Each listener generation of
// such a run has an operation user of its own (operationUser): the generation's own grant, under
// the name <nats_user>-operation with the inbox prefix _OPERATION.<instance_id>, which the observer
// user subscribes too, so the servers, the program map and the audit count the client's connection
// and requests as that generation's. It fails in every other run, which declares no such user, for
// a generation whose process does not run, and where ctx has ended.
func (v *DriverView) OperationClient(ctx context.Context, instanceID string) (OperationClient, error) {
	if err := ctx.Err(); err != nil {
		return OperationClient{}, err
	}
	w := v.w
	if !w.driver().declaresOperationUsers() {
		return OperationClient{}, fmt.Errorf("driver view: the run declares no operation client: only a run whose checks hold %s and whose listener build has the tag %s does",
			operationClientCheck, observationBuildTag)
	}
	user, ok := w.operationUsers[instanceID]
	if _, running := w.runningGeneration(instanceID); !ok || !running {
		return OperationClient{}, fmt.Errorf("driver view: %s is no running listener generation of the run", instanceID)
	}
	server, err := w.server(w.oc.Run.Run.ObserverServer)
	if err != nil {
		return OperationClient{}, err
	}
	return OperationClient{URL: w.natsURL(server, user.Name), InboxPrefix: user.InboxPrefix, NATSUser: user.Name}, nil
}

// DriverSettle is the settle side A runs after the last phase (README "Finalization", step 1): the
// phase and step it closed; when its producers, the step's schedule, stopped; the fence, the
// stream's last sequence the settle read to; when its deliveries settled, within the run's settle
// bound; the live work then, the step's deliveries from storage to receipt, each outstanding one
// (a delivery with no receipt whose recipient is not intentionally absent) and the intentionally
// absent sessions, whose deliveries it keeps apart; its consumer read, as its consumers line holds
// it; and its read of the census bucket.
type DriverSettle struct {
	Phase              string
	Step               int
	ProducersStoppedAt time.Time
	Fence              uint64
	SettledAt          time.Time
	LiveWork           StorageToReceiptSummary
	Outstanding        []LostDelivery
	Absent             []string
	Consumers          json.RawMessage
	Census             CensusRead
}

// CensusRead is the settle's read of the census bucket's committed record, census/frontier, as the
// harness's reading user (HarnessUser): when it started and completed, whether the bucket held the
// key, the entry's revision and value, and the read's error, empty where it answered. A bucket or a
// key the cluster does not hold is a read that found none.
type CensusRead struct {
	Bucket      string
	Key         string
	StartedAt   time.Time
	CompletedAt time.Time
	Found       bool
	Revision    uint64
	Value       []byte
	Error       string
}

// clone is a copy of s that shares no slice with it.
func (s DriverSettle) clone() DriverSettle {
	s.Outstanding, s.Absent, s.Consumers = slices.Clone(s.Outstanding), slices.Clone(s.Absent), bytes.Clone(s.Consumers)
	s.Census.Value = bytes.Clone(s.Census.Value)
	return s
}

// Settle is the run's settle after its last phase, a copy. Called before then, from a goroutine
// of the observer's own, it waits for the settle; it fails where the run ends without one or ctx
// ends. The settle is the run's own, which stops the producers once: reading it stops nothing.
func (v *DriverView) Settle(ctx context.Context) (DriverSettle, error) {
	return v.w.driver().awaitSettle(ctx)
}

// PauseRegistrations holds every registration of the run's sessions until resume, and returns once
// each registration already sent has its answer recorded, so a scrape between them reads a fixed
// set. A held registration cannot be cut short, so the caller resumes before it stops, moves or
// waits on anything that registers. It fails where the run has no session driver: before its first
// step starts its sessions, or once the run abandoned them at its cut.
func (v *DriverView) PauseRegistrations() (resume func(), err error) {
	v.w.recordMu.Lock()
	sessions := v.w.sessions
	v.w.recordMu.Unlock()
	if sessions == nil {
		return nil, errors.New("driver view: the run has no session driver: no step has started its sessions, or the run abandoned them at its cut")
	}
	driver, ok := sessions.workloadDriver.(*ListenerSessions)
	if !ok {
		return nil, errors.New("driver view: registration pauses need the listener driver")
	}
	return driver.PauseRegistrations(), nil
}

// StoredThrough waits until the run's own ordered stream consumer (OfferedTracker) has recorded
// the notification stream through seq (OfferedTracker.DrainTo), within ctx, and answers every
// message it recorded, through seq and past it, in stream order, a copy (OfferedTracker.Stored).
// It may be called from a hook or an observer's goroutine until the last finalizer returns; it
// fails where ctx ends first. Once the run ended its consumer records nothing more, so a seq past
// the last it recorded waits until ctx ends.
func (v *DriverView) StoredThrough(ctx context.Context, seq uint64) ([]StoredMessage, error) {
	if err := v.w.tracker.DrainTo(ctx, seq); err != nil {
		return nil, fmt.Errorf("driver view: %w", err)
	}
	return v.w.tracker.Stored(), nil
}

// publishSettle keeps the last step's settle, with the census bucket's read, for the run's
// observers (DriverView.Settle), in a run that selects an observer other than core.
func (w *loadWorkload) publishSettle(ctx context.Context) {
	d := w.driver()
	if !d.observed() {
		return
	}
	settle := w.stepSettle
	settle.Census = w.readCensus(ctx)
	select {
	case <-d.settled:
	default:
		d.settle = settle
		close(d.settled)
	}
}

// readCensus is the settle's read of the census bucket's committed record (censusstate.FrontierKey)
// as the harness's reading user, HarnessUser, on a connection of its own that it closes, within
// bus.RequestTimeout.
func (w *loadWorkload) readCensus(ctx context.Context) (read CensusRead) {
	read = CensusRead{Bucket: bus.CensusBucket, Key: censusstate.FrontierKey, StartedAt: time.Now().UTC()}
	defer func() { read.CompletedAt = time.Now().UTC() }()
	conn, err := nats.Connect(w.natsURLs(HarnessUser), nats.Name(HarnessUser), nats.CustomInboxPrefix(harnessCensusInboxPrefix),
		nats.Timeout(5*time.Second), nats.NoReconnect())
	if err != nil {
		read.Error = err.Error()
		return read
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		read.Error = err.Error()
		return read
	}
	readCtx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	kv, err := js.KeyValue(readCtx, bus.CensusBucket)
	switch {
	case errors.Is(err, jetstream.ErrBucketNotFound):
		return read
	case err != nil:
		read.Error = err.Error()
		return read
	}
	entry, err := kv.Get(readCtx, censusstate.FrontierKey)
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return read
	case err != nil:
		read.Error = err.Error()
		return read
	}
	read.Found, read.Revision, read.Value = true, entry.Revision(), bytes.Clone(entry.Value())
	return read
}

// DriverRecord is the run's record so far, each part a copy. Frames and Registrations are the
// frames the run's sessions read, each with its answer, and the registrations they sent, since the
// current step began; each earlier step's are in its entry of Phases (recipient_transcripts and
// registration_transcripts). Arrivals is each relay frame the sessions' own subscriptions received
// since the run's first step began, before an answer policy, the admission filter or an absent
// session's drop (ListenerSessions.Arrivals); connection probes are not frames. LiveSessions is
// each running session's spec, its assigned listener among it. After the workload cut, until the
// last finalizer returns, these four are what the run's sessions held when the run abandoned them.
// The JSON parts are as results.json holds them: Programs, the program map with each generation's
// start and end, a kill's among them; Processes; Events, Faults and Drives, the record of each
// event, fault and drive of the steps that ended, with the moves and evidence each recorded;
// ConsumerReads and the last consumer read, as its consumers line holds it; Phases, each step's
// live sessions, offered load, counts and offered label values; and the rule evaluator's section,
// its intervals among it. BaselineSeries is each series a generation of a baseline build
// (`commit: baseline`) served at the evaluator's start, by instance id. Ledger is the session
// driver's registrations and role claims over the whole run (DriverLedger), and RoleSends each send
// to a role the run made, in the order sent (DriverRoleSend). ConnectionGaps is each slow-consumer
// error, disconnect and reconnect the sessions' own connections reported since the first step began
// (ConnectionGap), and SubscriptionDrops each open relay subscription's dropped messages, read now
// (SubscriptionDrop); each is empty, never nil, where there is none.
type DriverRecord struct {
	At                time.Time
	Frames            []FrameTranscript
	Registrations     []RegistrationTranscript
	Arrivals          []RelayFrameArrival
	LiveSessions      []SessionSpec
	Programs          json.RawMessage
	Processes         json.RawMessage
	Events            json.RawMessage
	Faults            json.RawMessage
	Drives            json.RawMessage
	ConsumerReads     json.RawMessage
	LastConsumerRead  json.RawMessage
	Phases            json.RawMessage
	Evaluator         json.RawMessage
	BaselineSeries    map[string][]string
	Ledger            DriverLedger
	RoleSends         []DriverRoleSend
	ConnectionGaps    []ConnectionGap    `json:"connection_gaps"`
	SubscriptionDrops []SubscriptionDrop `json:"subscription_drops"`
}

// Record is the run's record so far (DriverRecord).
func (v *DriverView) Record() DriverRecord {
	w := v.w
	rec := DriverRecord{At: time.Now().UTC(), Frames: []FrameTranscript{}, Registrations: []RegistrationTranscript{},
		Arrivals: []RelayFrameArrival{}, LiveSessions: []SessionSpec{}, BaselineSeries: map[string][]string{},
		Ledger: DriverLedger{Sessions: []LedgerSession{}, Roles: []LedgerRole{}, Registrations: []RegistrationTranscript{}, Stops: []StopTranscript{}}, ConnectionGaps: []ConnectionGap{}, SubscriptionDrops: []SubscriptionDrop{}}
	if sessions := w.recordedSessions(); sessions != nil {
		rec.Ledger = sessions.driverLedger()
		rec.ConnectionGaps, rec.SubscriptionDrops = sessions.connectionGapRecords()
		rec.Frames, rec.Registrations = nonNilSlice(sessions.Transcripts()), nonNilSlice(sessions.Registrations())
		rec.Arrivals = nonNilSlice(sessions.Arrivals())
		sessions.mu.Lock()
		for _, spec := range sessions.specs {
			spec.Topics = slices.Clone(spec.Topics)
			rec.LiveSessions = append(rec.LiveSessions, spec)
		}
		sessions.mu.Unlock()
		slices.SortFunc(rec.LiveSessions, func(a, b SessionSpec) int { return strings.Compare(a.ID, b.ID) })
	}
	w.sampleMu.Lock()
	processes := w.processSnapshot()
	w.sampleMu.Unlock()
	// The run changes the program map's entries in place, so it is marshalled under recordMu. The
	// phases, events, faults and drives are only appended to and the consumer reads' pointers only
	// replaced, so copies of them are taken under it and marshalled after, as is the process
	// snapshot, whose pointers the sampler only replaces too.
	w.recordMu.Lock()
	programs, phases, consumerReads := workloadRaw(w.programs), slices.Clone(w.phases), w.consumerReads
	events, faults, drives := maps.Clone(w.events), maps.Clone(w.faults), maps.Clone(w.drives)
	rec.LastConsumerRead = bytes.Clone(w.lastConsumers)
	rec.RoleSends = append([]DriverRoleSend{}, w.roleSends...)
	w.recordMu.Unlock()
	rec.Programs, rec.Processes, rec.Phases, rec.ConsumerReads = programs, workloadRaw(processes), workloadRaw(phases), workloadRaw(consumerReads)
	rec.Events, rec.Faults, rec.Drives = workloadRaw(events), workloadRaw(faults), workloadRaw(drives)
	if w.evaluator != nil {
		evaluator := w.evaluator.engine.Record()
		rec.Evaluator = workloadRaw(evaluator)
		for _, read := range evaluator.MetricsAtStart {
			if read.Body == nil || !slices.ContainsFunc(w.oc.Run.Builds, func(b BuildSpec) bool { return b.Program == read.Program && b.Baseline }) {
				continue
			}
			if served, err := servedSeriesOf(read.Body); err == nil {
				rec.BaselineSeries[read.InstanceID] = slices.Sorted(maps.Keys(served))
			}
		}
	}
	return rec
}

// DriverRoleSend is one send to a role the run made (DriverRecord.RoleSends): the role; the path
// its request took, as the listener's envoy_role_sends_total names it, publish for a publish to the
// role's topic (notifications.role.<role>), the one route by which the run sends to a role; its
// caller class and caller as the listener classes the request's credential
// (cmd/listener/census_series.go, censusSeries.roleRequest): shared_token for the run's bearer,
// whose caller is the source session the request names, "" where it names none; the listener
// generation it was sent to, which answered it; when the answer came, zero while none has; and the
// answer's status, 0 for a send that got no answer.
type DriverRoleSend struct {
	Role        string
	Path        string
	CallerClass string
	Caller      string
	Instance    string
	At          time.Time
	Status      int
}

// roleSendAnswered records the answer of the run's role send at index i (offerRequest): when it
// came, and its status, 0 where response is nil. It is nothing for -1, a request that is no role
// send of an observed run.
func (w *loadWorkload) roleSendAnswered(i int, response *http.Response) {
	if i < 0 {
		return
	}
	at := time.Now().UTC()
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.roleSends[i].At = at
	if response != nil {
		w.roleSends[i].Status = response.StatusCode
	}
}

// OfferedLabel is the values one step offered of one label of the listener's that a series keeps
// whole: each value the step's own requests and messages carried, as the listener labels them
// (stepLabels). A phase record's offered_labels holds one for each of offeredLabelNames.
type OfferedLabel struct {
	Metric string   `json:"metric"`
	Label  string   `json:"label"`
	Values []string `json:"values"`
}

// offeredLabelNames are the metric and label of each OfferedLabel of a phase record, in its order.
var offeredLabelNames = [][2]string{
	{"envoy_registrations_total", "plugin"}, {"envoy_registrations_total", "plugin_version"},
	{"envoy_live_sessions", "plugin"}, {"envoy_live_sessions", "plugin_version"},
	{"envoy_webhook_deliveries_total", "route"}, {"envoy_webhook_deliveries_total", "event"}, {"envoy_webhook_deliveries_total", "hook"},
	{"envoy_messages_received_total", "source"}, {"envoy_messages_received_total", "topic_prefix"},
	{"envoy_listener_requests_total", "path"},
	{"envoy_webhook_body_refused_total", "path"},
	{"envoy_listener_start_time_seconds", "machine"},
}

// stepLabels is the values each step offered of offeredLabelNames, which only a run whose driver is
// observed keeps: from the step's start (begin) until its phase record takes them (take), the
// values each request the run sent a listener generation carried (offerRequest), the source and
// topic prefix of each message the stream stored (offerStored), and the machine of each listener
// generation that ran in the step (started). A value offered while no step is open is no step's.
type stepLabels struct {
	mu     sync.Mutex
	open   bool
	values map[[2]string]map[string]bool
	// machines is the ENVOY_MACHINE_ID the run gave each listener generation it started, by
	// instance id: the machine label of the generation's envoy_listener_start_time_seconds.
	machines map[string]string
}

func newStepLabels() *stepLabels {
	return &stepLabels{values: map[[2]string]map[string]bool{}, machines: map[string]string{}}
}

// begin opens a step, at whose start the listener generations running run.
func (l *stepLabels) begin(running []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = true
	clear(l.values)
	for _, instance := range running {
		if machine, ok := l.machines[instance]; ok {
			l.addLocked("envoy_listener_start_time_seconds", "machine", machine)
		}
	}
}

// started keeps the machine of the listener generation instance, which just started, and offers it
// in the open step. It is nothing for a run of core alone, which keeps no label.
func (l *stepLabels) started(instance, machine string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.machines[instance] = machine
	l.addLocked("envoy_listener_start_time_seconds", "machine", machine)
}

// add offers value of metric's label in the open step. It is nothing for a run of core alone.
func (l *stepLabels) add(metric, label, value string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addLocked(metric, label, value)
}

// addLocked is add with l.mu held.
func (l *stepLabels) addLocked(metric, label, value string) {
	if !l.open {
		return
	}
	name := [2]string{metric, label}
	if l.values[name] == nil {
		l.values[name] = map[string]bool{}
	}
	l.values[name][value] = true
}

// take closes the open step and answers what it offered of each of offeredLabelNames, in order,
// each label's values sorted.
func (l *stepLabels) take() []OfferedLabel {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = false
	offered := make([]OfferedLabel, 0, len(offeredLabelNames))
	for _, name := range offeredLabelNames {
		offered = append(offered, OfferedLabel{Metric: name[0], Label: name[1], Values: nonNilSlice(slices.Sorted(maps.Keys(l.values[name])))})
	}
	return offered
}

// runningListeners is the instance id of each listener generation whose process runs now, the
// edge's among them.
func (w *loadWorkload) runningListeners() []string {
	var running []string
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program != programListener {
			continue
		}
		for _, generation := range program.Generations {
			child := w.children[generation.InstanceID]
			if child == nil {
				continue
			}
			select {
			case <-child.Done():
			default:
				running = append(running, generation.InstanceID)
			}
		}
	}
	return running
}

// listenerGenerationAt is the instance id of the run file's listener generation whose address is
// address, "" where none has it. No two generations of a run file share an address.
func (w *loadWorkload) listenerGenerationAt(address string) string {
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program != programListener {
			continue
		}
		for _, generation := range program.Generations {
			if generation.Address == address {
				return generation.InstanceID
			}
		}
	}
	return ""
}

// listenerRoutes routes a /v1 request as the listener's own /v1 mux does, with the patterns
// cmd/listener/api.go's registerV1Routes registers at the harness's commit: the pattern it answers
// is the path label envoy_listener_requests_total counts the request under (startingGate.route),
// never the request's path.
var listenerRoutes = func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, pattern := range []string{
		"/v1/interests/subscribe", "/v1/interests/unsubscribe", "/v1/roles/set", "/v1/roles/set-if-holder", "/v1/roles/",
		"/v1/registry/", "/v1/sessions/{session}/successors", "/v1/legion/agents", "/v1/legion/agents/sessions/",
		"/v1/legion/agents/roles/", "/v1/legion/projects/", "/v1/interests/", "/v1/sessions", "/v1/sessions/",
		"/v1/sessions/{session}/relay", "/v1/messages/send", "/v1/messages/publish", "/v1", "/v1/",
	} {
		mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	}
	return mux
}()

// webhookLabelNone is the hook label of a Slack delivery in a listener build that serves
// envoy_webhook_deliveries_total (its build record's served_series).
const webhookLabelNone = "none"

// offerRequest takes req, a request the run sends, in a run whose driver is observed. To a listener
// generation, it offers the values req carries of offeredLabelNames, as the listener labels them,
// in the open step: a webhook delivery's route, event and hook (envoy_webhook_deliveries_total's,
// in a build that serves it: GitHub's X-GitHub-Event and X-GitHub-Hook-ID, a Slack event's kind by
// contracts.SlackKind and none) and its path, which the body budget's refusal counts under; a /v1
// request's route (listenerRoutes); and a registration's plugin and plugin version, trimmed as the
// listener counts them, for both envoy_registrations_total and envoy_live_sessions. A publish to a
// role's topic is a role send, which it appends to the run's role sends and answers the index of
// (roleSendAnswered); it answers -1 for every other request.
func (w *loadWorkload) offerRequest(req *http.Request) int {
	if !w.driver().observed() {
		return -1
	}
	instance := w.listenerGenerationAt(req.URL.Host)
	if instance == "" {
		return -1
	}
	path := req.URL.Path
	switch {
	case path == "/webhook/github":
		w.offerWebhook(path, "github", req.Header.Get("X-GitHub-Event"), req.Header.Get("X-GitHub-Hook-ID"))
		return -1
	case path == "/webhook/slack":
		var payload map[string]any
		_ = json.Unmarshal(requestBody(req), &payload)
		w.offerWebhook(path, "slack", contracts.SlackKind(payload), webhookLabelNone)
		return -1
	case path != "/v1" && !strings.HasPrefix(path, "/v1/"):
		return -1
	}
	_, route := listenerRoutes.Handler(req)
	w.labels.add("envoy_listener_requests_total", "path", route)
	if req.Method != http.MethodPost || (route != "/v1/interests/subscribe" && route != "/v1/messages/publish") {
		return -1
	}
	var body struct {
		Topic         string `json:"topic"`
		SourceSession string `json:"source_session"`
		Plugin        string `json:"plugin"`
		PluginVersion string `json:"plugin_version"`
	}
	if json.Unmarshal(requestBody(req), &body) != nil {
		return -1
	}
	if route == "/v1/interests/subscribe" {
		for _, metric := range []string{"envoy_registrations_total", "envoy_live_sessions"} {
			w.labels.add(metric, "plugin", strings.TrimSpace(body.Plugin))
			w.labels.add(metric, "plugin_version", strings.TrimSpace(body.PluginVersion))
		}
		return -1
	}
	role, ok := strings.CutPrefix(body.Topic, contracts.RoleTopicPrefix)
	if !ok {
		return -1
	}
	class := metrics.Other
	if req.Header.Get("Authorization") == "Bearer "+w.apiToken {
		class = "shared_token"
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.roleSends = append(w.roleSends, DriverRoleSend{Role: role, Path: "publish", CallerClass: class, Caller: body.SourceSession, Instance: instance})
	return len(w.roleSends) - 1
}

// offerWebhook offers a webhook delivery's route, event and hook, and its path, in the open step.
func (w *loadWorkload) offerWebhook(path, route, event, hook string) {
	w.labels.add("envoy_webhook_deliveries_total", "route", route)
	w.labels.add("envoy_webhook_deliveries_total", "event", event)
	w.labels.add("envoy_webhook_deliveries_total", "hook", hook)
	w.labels.add("envoy_webhook_body_refused_total", "path", path)
}

// requestBody is a copy of req's body, nil where req has none it can read again.
func requestBody(req *http.Request) []byte {
	if req.GetBody == nil {
		return nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil
	}
	defer body.Close()
	data, _ := io.ReadAll(body)
	return data
}

// offerStored offers, in the open step, the source and topic prefix (metrics.TopicPrefix) of a
// message the stream stored on subject, data, whose envelope is env, as a listener's delivery counts
// it in envoy_messages_received_total: only an envelope the listener decodes (contracts.ValidateWire
// and Envelope.Validate, as decodeStoredEnvelope reads it), and no forward copy, a message on an
// agent subject whose envelope names another topic, which the listener acknowledges uncounted.
func (w *loadWorkload) offerStored(subject string, data []byte, env listenerwire.Envelope) {
	if contracts.ValidateWire(data) != nil || env.Validate() != nil {
		return
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) && env.Topic != subject {
		return
	}
	w.labels.add("envoy_messages_received_total", "source", env.Source)
	w.labels.add("envoy_messages_received_total", "topic_prefix", metrics.TopicPrefix(env.Topic))
}

// Probe is the run's probe and the start of each of its generations (ProbeControl.Generations),
// nil where the run names no probe.
func (v *DriverView) Probe() ProbeControl {
	if v.w.probeControl == nil {
		return nil
	}
	return v.w.probeControl
}

// GenerationScrape is the rule evaluator's last scrape of one program generation as Prometheus's
// targets API answers it: the generation, the target's scrape URL, and its lastScrape, health and
// error; LastScrape is zero for a target Prometheus has not scraped yet.
type GenerationScrape struct {
	Program    string
	InstanceID string
	ScrapeURL  string
	LastScrape time.Time
	Health     string
	Error      string
}

// LastScrapes reads the rule evaluator's /api/v1/targets now and answers the last scrape of each
// generation of the run that Prometheus scrapes, in the run file's order. It fails before the
// evaluator's start and once it stopped.
func (v *DriverView) LastScrapes(ctx context.Context) ([]GenerationScrape, error) {
	e := v.w.evaluator
	if e == nil {
		return nil, errors.New("driver view: the run has no rule evaluator")
	}
	body, err := e.engine.get(ctx, e.engine.base+evaluatorTargetsPath)
	if err != nil {
		return nil, fmt.Errorf("driver view: the rule evaluator's targets: %w", err)
	}
	targets, err := parseTargetsAnswer(body)
	if err != nil {
		return nil, fmt.Errorf("driver view: the rule evaluator's targets: %w", err)
	}
	scrapes := []GenerationScrape{}
	for _, program := range v.w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			url := "http://" + generation.Address + metricsPath
			for _, t := range targets {
				if t.ScrapeURL == url {
					scrapes = append(scrapes, GenerationScrape{Program: program.Program, InstanceID: generation.InstanceID, ScrapeURL: t.ScrapeURL,
						LastScrape: t.LastScrape, Health: t.Health, Error: t.LastError})
				}
			}
		}
	}
	return scrapes, nil
}

// readerCaseClauses are the clauses of the census and binding freshness reader cases (COUNTERS.md,
// "The reader cases"): stored-row eligibility, record-only loss, full erasure and the same sequence
// at a new time, of h-v-recipients, whose stable profile runs are of that check too, and the two
// binding freshness cases of h-v-traffic.
var readerCaseClauses = []string{
	"recipients.eligibility", "recipients.record-loss", "recipients.full-erasure", "recipients.baseline-clock",
	"traffic.binding-gauges", "traffic.binding-freshness",
}

// readerCaseRun is whether the manifest of one of checks holds a reader case's clause.
func readerCaseRun(checks []string) bool {
	for _, check := range checks {
		manifest, ok := CheckClauseManifest(check)
		if !ok {
			continue
		}
		for _, id := range readerCaseClauses {
			if _, ok := manifest.Clause(id); ok {
				return true
			}
		}
	}
	return false
}

// ReaderCaseDriver is the parts of the census and binding freshness reader cases (COUNTERS.md, "The
// reader cases") that act on the running driver, for side B's CensusCaseRun and GaugeCaseRun. Each
// acts on the run: a case calls them from a hook at MomentProducersStopped or MomentBeforeEndStop,
// or after Profile returns, while the run's goroutine waits for it.
type ReaderCaseDriver struct {
	// Replicas is the run's replica controller: it starts a listener's later generation of the run
	// file and waits until it is ready, sends a generation SIGKILL or SIGTERM after a process sample,
	// awaits its Wait result and both EOFs, recording its end in the program map, and names the
	// run's sessions assigned to it.
	Replicas ReplicaController
	// NextInstance names the run file's generation of a listener that comes after replica's, the
	// one that replaces it, and is empty where the run file names none.
	NextInstance func(replica ReplicaProcess) string
	// Register sends one normal registration of session sessionID through the /v1 of the listener
	// generation instance: its own agent subject where selfSubscribed, and topics.
	Register func(ctx context.Context, instance, sessionID string, selfSubscribed bool, topics []string) error
	// ClaimRole claims role for session sessionID through the /v1 of the listener generation
	// instance.
	ClaimRole func(ctx context.Context, instance, sessionID, role string) error
	// Profile waits until the run's profile has run: every phase's producers stopped and the last
	// step settled. It fails where the run ended first or ctx ends.
	Profile func(ctx context.Context) error
	// DeliverRole publishes one marked message to role through the /v1 of the listener generation
	// instance, and waits within the run's settle bound, at least driveMinBound, until the role's
	// holder among the run's sessions reads a frame of a stored copy of it from instance's own
	// connection, whose inbox prefix its reply subject carries.
	DeliverRole func(ctx context.Context, instance, role string) error
	// RecreateDurable deletes the binding durable of machine machineID (bus.ListenerDurable) as
	// harness-admin and creates it again with the configuration it had.
	RecreateDurable func(ctx context.Context, machineID string) error
	// HarnessConn is the run's own harness connection, as harness-admin to the run's observer
	// server, the one SetupContext.Conn gives a setup hook, for a census case's reads and changes of
	// the notification stream, the census bucket and its durable, the interest bucket and the case's
	// private test stream. It is given only in a run of a census case variant (censusCaseVariants),
	// and nil in every other run. A case uses it only from a hook at MomentProducersStopped or
	// MomentBeforeEndStop, once the profile's producers have stopped, and never closes it: the run
	// closes it at its end.
	HarnessConn *nats.Conn
}

// censusCaseVariants are the variants of the census reader cases, whose runs give a case the
// run's harness connection (ReaderCaseDriver.HarnessConn).
var censusCaseVariants = []string{VariantCensusEligibility, VariantCensusRecordLoss, VariantCensusFullErasure, VariantCensusSameSequence}

// ReaderCases is the driver-held parts of the reader cases, given only in a run whose check's
// manifest names a reader case (readerCaseClauses), and nil in every other run.
func (v *DriverView) ReaderCases() *ReaderCaseDriver {
	w := v.w
	if d := w.driver(); d == nil || !d.readerCases {
		return nil
	}
	cases := &ReaderCaseDriver{
		Replicas:     readerCaseReplicas{work: w},
		NextInstance: w.nextInstance,
		Register: func(ctx context.Context, instance, sessionID string, selfSubscribed bool, topics []string) error {
			client, err := w.listenerClient(instance)
			if err != nil {
				return err
			}
			_, err = client.Subscribe(ctx, listenerwire.SubscribeRequest{SessionID: sessionID, SelfSubscribed: selfSubscribed, Topics: append([]string{}, topics...)})
			return err
		},
		ClaimRole: func(ctx context.Context, instance, sessionID, role string) error {
			client, err := w.listenerClient(instance)
			if err != nil {
				return err
			}
			return client.SetRole(ctx, sessionID, role, "")
		},
		Profile: func(ctx context.Context) error {
			_, err := w.driver().awaitSettle(ctx)
			return err
		},
		DeliverRole:     w.deliverRole,
		RecreateDurable: w.recreateDurable,
	}
	if slices.Contains(censusCaseVariants, w.oc.Run.Run.Variant) {
		cases.HarnessConn = w.conn
	}
	return cases
}

// readerCaseReplicas is the run's replica controller for the reader cases: workloadReplicas over
// the run's sessions as they are at each call.
type readerCaseReplicas struct{ work *loadWorkload }

func (r readerCaseReplicas) replicas() workloadReplicas {
	return workloadReplicas{work: r.work, sessions: r.work.currentSessions()}
}

func (r readerCaseReplicas) StartReplacement(ctx context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	return r.replicas().StartReplacement(ctx, old, id)
}

func (r readerCaseReplicas) WaitReady(ctx context.Context, replica ReplicaProcess) error {
	return r.replicas().WaitReady(ctx, replica)
}

func (r readerCaseReplicas) SIGKILL(ctx context.Context, replica ReplicaProcess) error {
	return r.replicas().SIGKILL(ctx, replica)
}

func (r readerCaseReplicas) SIGTERM(ctx context.Context, replica ReplicaProcess) error {
	return r.replicas().SIGTERM(ctx, replica)
}

func (r readerCaseReplicas) Wait(ctx context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
	return r.replicas().Wait(ctx, replica)
}

func (r readerCaseReplicas) AssignedSessions(ctx context.Context, replica ReplicaProcess) ([]string, error) {
	return r.replicas().AssignedSessions(ctx, replica)
}

// nextInstance is the instance id of the run file's generation of replica's program after
// replica's own, empty where it names none.
func (w *loadWorkload) nextInstance(replica ReplicaProcess) string {
	program, _, ok := w.generationOf(replica.InstanceID)
	if !ok {
		return ""
	}
	i := slices.IndexFunc(program.Generations, func(g RunGeneration) bool { return g.InstanceID == replica.InstanceID })
	if i+1 >= len(program.Generations) {
		return ""
	}
	return program.Generations[i+1].InstanceID
}

// listenerClient is the client of the listener generation instance, which the run started.
func (w *loadWorkload) listenerClient(instance string) (*listenerclient.Client, error) {
	program, _, ok := w.generationOf(instance)
	client := w.clients[instance]
	if !ok || program.Program != programListener || client == nil {
		return nil, fmt.Errorf("reader case: %s is no listener generation the run started", instance)
	}
	return client, nil
}

// deliverRole is ReaderCaseDriver.DeliverRole.
func (w *loadWorkload) deliverRole(ctx context.Context, instance, role string) error {
	client, err := w.listenerClient(instance)
	if err != nil {
		return err
	}
	_, generation, _ := w.generationOf(instance)
	sessions := w.currentSessions()
	if sessions == nil {
		return errors.New("reader case: the run's sessions are not running, so no session holds a role")
	}
	sessions.mu.Lock()
	holder := sessions.roles[role]
	sessions.mu.Unlock()
	if holder == "" {
		return fmt.Errorf("reader case: no session of the run holds role %s", role)
	}
	fence, err := w.drainStream(ctx)
	if err != nil {
		return fmt.Errorf("reader case: the stream's fence before the role delivery: %w", err)
	}
	marker := fmt.Sprintf("deliver_role %s seed %d at %d", role, w.oc.Run.Run.Seed, time.Now().UnixNano())
	if err := client.Publish(ctx, listenerwire.PublishRequest{MessageBody: listenerwire.MessageBody{Source: "agent", Message: marker},
		Topic: "notifications.role." + role}); err != nil {
		return fmt.Errorf("reader case: publish to role %s through %s: %w", role, instance, err)
	}
	bound := max(w.oc.Run.Settle, driveMinBound)
	deadline := time.Now().Add(bound)
	for {
		stored, err := w.markedMessages(ctx, fence, marker, func(string) bool { return true })
		if err != nil {
			return fmt.Errorf("reader case: the role delivery's stored copies: %w", err)
		}
		frames := sessions.Transcripts()
		for _, m := range stored {
			if slices.ContainsFunc(frames, func(f FrameTranscript) bool {
				return f.SessionID == holder && f.StreamSeq == m.StreamSeq && strings.HasPrefix(f.ReplyInbox, generation.InboxPrefix+".")
			}) {
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("reader case: role %s's holder %s read no frame of the message through %s within %s", role, holder, instance, bound)
		}
		if err := workloadSleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

// recreateDurable is ReaderCaseDriver.RecreateDurable.
func (w *loadWorkload) recreateDurable(ctx context.Context, machineID string) error {
	name := bus.ListenerDurable(machineID)
	consumer, err := w.js.Consumer(ctx, bus.Stream, name)
	if err != nil {
		return fmt.Errorf("reader case: read the binding durable %s: %w", name, err)
	}
	config := consumer.CachedInfo().Config
	if err := w.js.DeleteConsumer(ctx, bus.Stream, name); err != nil {
		return fmt.Errorf("reader case: delete the binding durable %s: %w", name, err)
	}
	if _, err := w.js.CreateConsumer(ctx, bus.Stream, config); err != nil {
		return fmt.Errorf("reader case: create the binding durable %s again: %w", name, err)
	}
	return nil
}
