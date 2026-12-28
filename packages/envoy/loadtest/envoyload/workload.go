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

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsgrant"
)

//go:embed testdata/introspection-active.json
var workloadIdentityTemplate []byte

// WorkloadServer identifies a node's loopback listeners. ControlDir belongs to
// envoy-node in that node's container; cgroup files must be read through it.
// LogFile is the server's log, which envoy-node has the server write (its -log),
// empty for a server whose log the run cannot read (DriverView.ServerLogs).
// StoreDir is the server's JetStream store directory in its container, one under
// the work directory where empty.
type WorkloadServer struct {
	Name        string
	ClientPort  int
	MonitorPort int
	ProfPort    int
	ClusterPort int
	ControlDir  string
	LogFile     string
	StoreDir    string
}

// WorkloadRuntimeOptions replaces process and network boundaries, not the load
// executor or its recorder. Options belong to a context, so parallel attempts do
// not change one another's factories. Nil hooks use the external Job runtime.
// ReloadAuth must wait for every server to finish reloading, not only acknowledge its signal.
// NATSStoreClass is the storage class of the Job's store volumes, which the record keeps (StoreVolume).
// ProgressBound is how long the run may write no event part before its progress watch ends it
// failed (watchProgress); progressBound where 0. ExpiryAge and ExpiryWait are the MaxAge that
// expired_or_restored_stream sets and its wait before that; faultExpiryAge and faultExpiryWait
// where 0. SlowInterval is how often a slow recipient of the slow_recipients event gives a receipt;
// SlowRecipientInterval where 0. LeaderSettle is how long kill_nats_server waits between the move of
// the stream's leadership and the kill, and RevokedWatch how long revoke_credential sends to a
// session after its revocation; leaderSettle and revokedWatch where 0.
// NodeLostAfter is how long a node may take to answer one command, and
// a server to load the configuration that a reload names; defaultNodeLostAfter where 0.
// DirectReadWait is how long two_failed_requests takes its listener to wait for a read that gets no
// answer; directReadWait where 0.
type WorkloadRuntimeOptions struct {
	Servers           []WorkloadServer
	Fetch             DigestFetcher
	Build             CommitBuilder
	RepoDir           string
	HTTP              *http.Client
	Command           func(context.Context, string, ...string) *exec.Cmd
	StartCluster      func(context.Context, AuthClusterSpec, []string) error
	ReloadAuth        func(context.Context, AuthClusterSpec) error
	ReadStep          func(context.Context, StepServer, string) ([]byte, error)
	Schedule          func(ResolvedProfile, int64, time.Duration) (Schedule, error)
	NATSController    NATSClusterController
	SampleInterval    time.Duration
	ReadyTimeout      time.Duration
	NodeLostAfter     time.Duration
	ExpiryAge         time.Duration
	ExpiryWait        time.Duration
	DirectReadWait    time.Duration
	ProgressBound     time.Duration
	NATSStoreClass    string
	AuditReads        AuditReads
	AuditClock        AuditClock
	AuditConnect      func(AuditConnectionConfig, AuditSink) (AuditConn, error)
	DriveHooks        *DriveHooks
	CorpusClient      *StorageClient
	CorpusBucket      string
	HarnessCheckout   string
	PrometheusFetch   ArchiveFetch
	PrometheusAddress string
	SetupHooks        []NamedSetupHook
	EventBracketHooks []EventBracketHook
	ConnzPageLimit    int
	SlowInterval      time.Duration
	LeaderSettle      time.Duration
	RevokedWatch      time.Duration
}

type workloadRuntimeKey struct{}

// WithWorkloadRuntimeOptions sets boundaries for one attempt. In-process tests
// still write authorization/configuration, observe JetStream, drive the listener
// protocol, collect required reads and publish through AttemptRecorder.
func WithWorkloadRuntimeOptions(ctx context.Context, options WorkloadRuntimeOptions) context.Context {
	return context.WithValue(ctx, workloadRuntimeKey{}, options)
}

type loadWorkload struct {
	oc              *ObserverContext
	opts            WorkloadRuntimeOptions
	secret          string
	apiToken        string
	webhookSecret   string
	profileWebhooks profileWebhookRuntime
	profileState    *profileStateSource
	auth            AuthClusterSpec
	conn            *nats.Conn
	js              jetstream.JetStream
	legacy          nats.JetStreamContext
	streamsMu       sync.Mutex
	streams         []string
	tracker         *OfferedTracker
	ledger          *RecipientLedger
	broker          *BrokerStandIn
	brokerURL       string
	brokerFile      string
	clients         map[string]*listenerclient.Client
	programs        []map[string]any
	routes          []map[string]any
	notRun          []map[string]any
	steps           []StepRecord
	phases          []PhaseRecord
	unclockedStep   string
	events          map[string][]EventRecord
	faults          map[string][]EventRecord
	drives          map[string][]EventRecord
	children        map[string]*ProcessSpool
	unmeasured      map[string]bool
	resources       map[string]*R3Process
	postgres        *processTree
	serverSamples   map[string]*serverProcessSample
	consumerReads   R3ConsumerReads
	consumerCounts  []consumerCount
	kvRows          []kvSequences
	fetchRows       []stepFetches
	storedRows      *ObservationParts
	citedParts      []string
	listResendAfter time.Duration
	answers         []workloadAnswer
	answerID        atomic.Uint64
	answerFile      *os.File
	answerFileMu    sync.Mutex
	answerSpills    sync.WaitGroup
	answerErr       error
	replayParts     []string

	replayAnswerSamples    []float64
	replayScheduledSamples []float64
	replayAnswerStatuses   map[string]int
	replayAnswerCount      int

	publishAcks       timedSamples
	fetchTimes        timedSamples
	lastEvent         *EventContext
	sessions          *workloadSessions
	readID            atomic.Uint64
	nodeID            atomic.Uint64
	killedHolders     int
	hz                uint64
	dsn               string
	dispatchURL       string
	questionURL       string
	beforeCounters    map[string]bool
	audit             *workloadAudit
	corpusDir         string
	replay            *workloadReplay
	evaluator         *workloadEvaluator
	setupHooks        []NamedSetupHook
	setup             []SetupRecord
	probeControl      *workloadProbe
	probeTokenFile    string
	stepSettle        DriverSettle
	labels            *stepLabels
	sessionIdentities sessionIdentityPool
	identity          map[string]map[string]string

	lastPart atomic.Int64
	endsAt   atomic.Pointer[time.Time]
	progress stepProgress

	programMu          sync.RWMutex
	mu                 sync.Mutex
	partMu             sync.Mutex
	part               int
	sampleMu           sync.Mutex
	authReloadMu       sync.Mutex
	killMu             sync.Mutex
	killWindow         *consumerKillWindow
	soleCopies         []soleCopy
	windowOpens        chan struct{}
	jszReading         map[string]time.Time
	afterKillWindowCut func()
	withDeadline       func(context.Context, time.Time) (context.Context, context.CancelFunc)
	jszHTTP            *http.Client
	recordMu           sync.Mutex
	lastConsumers      json.RawMessage
	streamReads        streamReadTracker
	abandoned          *workloadSessions
	roleSends          []DriverRoleSend
	observerMu         sync.Mutex
	observer           *nats.Conn
	observerEntry      map[string]any
	observerClosed     bool
	shutdownOnce       sync.Once
	shutdownHooks      *driverHooksRecord
}

const workloadPerson = "load-person@example.invalid"

const workloadProject = "LOAD"

func setWorkloadIdentity(h http.Header, path, token string) {
	if strings.HasPrefix(path, "/api/") {
		h.Set("X-Dispatch-User", workloadPerson)
	} else {
		h.Set("Authorization", "Bearer "+token)
	}
}

const clientIdleLimit = 5 * time.Second

func pooledTransport() *http.Transport {
	pooled := http.DefaultTransport.(*http.Transport).Clone()
	pooled.MaxIdleConns, pooled.MaxIdleConnsPerHost = 0, maxOutstandingActions
	pooled.IdleConnTimeout = clientIdleLimit
	pooled.DialContext = countedDial(pooled.DialContext)
	return pooled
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
	t.work.noteCall(req)
	roleSend := t.work.offerRequest(req)
	if skipped, _ := req.Context().Value(replayAnswerKey{}).(bool); skipped {
		return tracedTransport{t.base}.RoundTrip(req)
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
	if answer.Kind == "send_role" && !answer.Control {
		t.work.tracker.RecordRoleSend(start.UTC())
	}
	response, err := tracedTransport{t.base}.RoundTrip(req)
	if kind != "" {
		if err == nil {
			response, err = wholeAnswer(response)
		}
		end := time.Now()
		answer.answered(start, end)
		answer.Status = "transport_error"
		if response != nil {
			answer.Status = strconv.Itoa(response.StatusCode)
		}
		answer.Connection = failedCallConnection(err)
		t.work.recordAnswer(answer)
	}
	t.work.roleSendAnswered(roleSend, response)
	return response, err
}

func wholeAnswer(response *http.Response) (*http.Response, error) {
	body, err := io.ReadAll(response.Body)
	if err := errors.Join(err, response.Body.Close()); err != nil {
		return nil, fmt.Errorf("the answer broke off after its %d: %w", response.StatusCode, err)
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}

const (
	redeliverWebhooksMode = "redeliver-webhooks"
	redeliverWebhooksWhy  = "the workload does not start a GitHub hook-deliveries API stand-in"
)

func workloadServerPorts(i int) WorkloadServer {
	return WorkloadServer{ClientPort: 14220 + i, MonitorPort: 18220 + i, ProfPort: 16060 + i, ClusterPort: 16220 + i}
}

func buildLoadWorkload(ctx context.Context, oc *ObserverContext) (LoadWorkload, error) {
	if oc == nil || oc.Run == nil || oc.Recorder == nil || oc.WorkDir == "" {
		return nil, errors.New("load workload: run, recorder and working directory are required")
	}
	opts, _ := ctx.Value(workloadRuntimeKey{}).(WorkloadRuntimeOptions)
	if len(opts.Servers) == 0 {
		for i := range 3 {
			server := workloadServerPorts(i)
			server.Name = fmt.Sprintf("nats-%d", i)
			server.ControlDir = filepath.Join(oc.WorkDir, "control", server.Name)
			server.LogFile = filepath.Join(oc.WorkDir, "out", server.Name+".log")
			server.StoreDir = natsStoreDir
			opts.Servers = append(opts.Servers, server)
		}
	}
	if opts.ReadyTimeout == 0 {
		opts.ReadyTimeout = defaultReadyTimeout
	}
	opts.SampleInterval = cmp.Or(opts.SampleInterval, defaultSampleInterval)
	opts.ProgressBound = cmp.Or(opts.ProgressBound, progressBound)
	if opts.Command == nil {
		opts.Command = func(_ context.Context, name string, args ...string) *exec.Cmd { return exec.Command(name, args...) }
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
		transport = pooledTransport()
	}
	client.Transport = workloadTransport{base: transport, work: w}
	w.opts.HTTP = client
	untimed := *client
	untimed.Timeout = 0
	w.jszHTTP = &untimed
	for _, spec := range oc.Run.Builds {
		if spec.Drive == "" {
			w.beforeCounters[spec.Program] = spec.BeforeCounters
		}
	}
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
			result, err := BuildProgram(ctx, spec, filepath.Join(oc.WorkDir, "builds", spec.binaryFile()), opts.Fetch, opts.Build)
			if err != nil {
				return nil, err
			}
			results = append(results, result)
		}
		oc.Recorder.RecordBuilds(results)
	}
	for _, result := range results {
		if result.Error != nil {
			return nil, fmt.Errorf("build %s: %s", buildName(result.Program, result.Drive), *result.Error)
		}
	}
	return w, nil
}

const defaultSampleInterval = 10 * time.Second

const defaultNodeLostAfter = 30 * time.Second

const defaultReadyTimeout = 90 * time.Second

var errNodeSilent = errors.New("the node gave no answer")

func newLoadWorkload(oc *ObserverContext, opts WorkloadRuntimeOptions) *loadWorkload {
	noGap := 0.0
	w := &loadWorkload{
		oc: oc, opts: opts, tracker: NewOfferedTracker(), ledger: NewRecipientLedger(),
		clients: map[string]*listenerclient.Client{}, children: map[string]*ProcessSpool{}, unmeasured: map[string]bool{}, streams: []string{bus.Stream},
		resources: map[string]*R3Process{}, events: map[string][]EventRecord{},
		faults: map[string][]EventRecord{}, drives: map[string][]EventRecord{},
		beforeCounters: map[string]bool{}, consumerReads: R3ConsumerReads{IntervalS: opts.SampleInterval.Seconds(), MaxGapS: &noGap, Streams: map[string]R3StreamReads{}},
		programs: []map[string]any{}, routes: []map[string]any{}, notRun: []map[string]any{},
		steps: []StepRecord{}, phases: []PhaseRecord{},
		answers: make([]workloadAnswer, 0, answerBatchSize), withDeadline: context.WithDeadline,
	}
	if oc != nil && oc.Driver.observed() {
		w.labels = newStepLabels()
	}
	return w
}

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

const (
	processStartRow   = "process_start"
	processSampleRow  = "process_sample"
	consumersRow      = "consumers"
	serviceReadersRow = "profile_service_readers"
	roleReleaseRow    = "profile_role_release"
	loadErrorRow      = "load_error"

	serviceReadersDrained = "drained"
)

func (w *loadWorkload) cutAt(at time.Time) time.Time {
	end := at.Add(cmp.Or(w.oc.FinalizationBound, DefaultFinalizationBound))
	w.endsAt.Store(&end)
	return end
}

func (w *loadWorkload) writePart(ctx context.Context, lines []json.RawMessage) (ObjectRef, error) {
	if err := ctx.Err(); err != nil {
		return ObjectRef{}, err
	}
	deadline := time.Now().Add(answerPartBound)
	if end := w.endsAt.Load(); end != nil && end.Before(deadline) {
		deadline = *end
	}
	writeCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	ref, err := w.oc.Recorder.WriteEventPart(writeCtx, w.part, lines)
	if err == nil {
		w.part++
		w.lastPart.Store(time.Now().UnixNano())
	}
	return ref, err
}

func (w *loadWorkload) emitLoadErrors(ctx context.Context, failed []LoadError) error {
	w.partMu.Lock()
	defer w.partMu.Unlock()
	for part := range slices.Chunk(failed, replayLinesPerPart) {
		lines := make([]json.RawMessage, len(part))
		for i, one := range part {
			lines[i] = workloadRaw(workloadEventLine{one.EndedAt, loadErrorRow, one})
		}
		if _, err := w.writePart(ctx, lines); err != nil {
			return err
		}
	}
	return nil
}

func (w *loadWorkload) emit(ctx context.Context, kind string, value any) error {
	_, err := w.emitPart(ctx, kind, value)
	return err
}

func (w *loadWorkload) emitPart(ctx context.Context, kind string, value any) (ObjectRef, error) {
	line, err := json.Marshal(workloadEventLine{time.Now().UTC(), kind, value})
	if err != nil {
		return ObjectRef{}, err
	}
	w.partMu.Lock()
	defer w.partMu.Unlock()
	return w.writePart(ctx, []json.RawMessage{line})
}

func (w *loadWorkload) emitCited(ctx context.Context, kind string, value any) error {
	ref, err := w.emitPart(ctx, kind, value)
	if err != nil {
		return err
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.citedParts = append(w.citedParts, ref.Object)
	return nil
}

var readNameReplacer = strings.NewReplacer("/", "_", "?", "_", "&", "_")

func (w *loadWorkload) readName(server, path string) string {
	return fmt.Sprintf("reads/%06d-%s-%s", w.readID.Add(1), server, readNameReplacer.Replace(path))
}

func (w *loadWorkload) storeRead(ctx context.Context, server, path string, raw []byte) (ObjectRef, error) {
	return w.oc.Recorder.Store.InsertOnce(ctx, w.readName(server, path), octetStream, raw)
}

func workloadRaw(value any) json.RawMessage {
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
		}
	}
	maxSessions, eventSessions, killedHolders := 0, 0, 0
	for _, phase := range w.oc.Run.Phases {
		for _, profile := range phase.Profiles {
			maxSessions = max(maxSessions, int(profile.Axes.LiveSessions.Value+0.5))
		}
		for _, event := range phase.Events {
			switch event.Name {
			case "register":
				count, err := eventCount(event.Params, "sessions", 1)
				if err != nil {
					return nil, err
				}
				eventSessions += count
			case "role_holder_kill":
				killedHolders++
			}
		}
	}
	sessionIDs := make([]string, 0, maxSessions+eventSessions)
	for i := range maxSessions {
		sessionIDs = append(sessionIDs, scheduleSessionID(i))
	}
	for i := range eventSessions {
		sessionIDs = append(sessionIDs, fmt.Sprintf("load-event-%08d", i+1))
	}
	for i := range killedHolders {
		holder, next := killedHolderSessions(i + 1)
		sessionIDs = append(sessionIDs, holder, next)
	}
	for _, id := range sessionIDs {
		if err := refuseReserved(reservations, id); err != nil {
			return nil, err
		}
		user, err := NewSessionUser(id, w.secret)
		if err != nil {
			return nil, err
		}
		w.auth.Users = append(w.auth.Users, user)
	}
	for _, prefix := range slices.Sorted(maps.Keys(reservations)) {
		for n := range reservations[prefix].count {
			user, err := NewSessionUser(sessionIdentityID(prefix, n+1), w.secret)
			if err != nil {
				return nil, err
			}
			w.auth.Users = append(w.auth.Users, user)
		}
	}
	w.sessionIdentities.prefixes = reservations
	if w.driver().observed() {
		var prefixes []string
		for _, program := range w.oc.Run.Run.Programs {
			for _, generation := range program.Generations {
				prefixes = append(prefixes, generation.InboxPrefix)
			}
		}
		user, err := NewObserverUser(w.secret, prefixes)
		if err != nil {
			return nil, err
		}
		w.auth.Users = append(w.auth.Users, user)
	}
	authDir := filepath.Join(w.oc.WorkDir, "nats", "auth")
	if err := WriteAuthDir(authDir, w.auth); err != nil {
		return nil, err
	}
	var configs []string
	var configBytes []byte
	for _, server := range w.opts.Servers {
		var routes []string
		for _, peer := range w.opts.Servers {
			if peer.Name != server.Name {
				routes = append(routes, fmt.Sprintf("nats://127.0.0.1:%d", peer.ClusterPort))
			}
		}
		if len(routes) == 0 {
			routes = []string{fmt.Sprintf("nats://127.0.0.1:%d", server.ClusterPort)}
		}
		opts := w.auth.ServerOptions(ServerConfigOptions{
			ServerName: server.Name, ClusterName: "envoy-load",
			ClientPort: server.ClientPort, MonitorPort: server.MonitorPort,
			ProfPort: server.ProfPort, ClusterPort: server.ClusterPort,
			StoreDir: cmp.Or(server.StoreDir, filepath.Join(w.oc.WorkDir, "nats", server.Name)), Routes: routes,
		}, "auth")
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
	var cluster map[string]any
	servers := []map[string]any{}
	ids := map[string]bool{}
	for _, server := range w.opts.Servers {
		var connection *nats.Conn
		var err error
		for {
			connection, err = nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", server.ClientPort),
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
			cluster = map[string]any{
				"chart_archive": renderedChart(),
				"config_sha256": sha256Hex(configBytes), "accounts": accounts, "streams": []any{},
			}
			if server.StoreDir == natsStoreDir {
				cluster["store_volume"] = natsStoreRates(w.opts.NATSStoreClass, w.oc.Run.Run.NATS.StoreGiB)
			}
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
	if err := w.openJetStream(); err != nil {
		return cluster, err
	}
	var stream jetstream.Stream
	for {
		attemptCtx, attemptCancel := context.WithTimeout(readyCtx, 5*time.Second)
		stream, err = w.js.CreateOrUpdateStream(attemptCtx, jetstream.StreamConfig{
			Name: bus.Stream, Subjects: append(bus.StreamCarriedSubjects(), "notifications.load.>"), Replicas: len(w.opts.Servers),
			Storage: jetstream.FileStorage, Retention: jetstream.LimitsPolicy,
		})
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
		return cluster, fmt.Errorf("load cluster: read stream %s: %w", bus.Stream, err)
	}
	if info.Config.Replicas != len(w.opts.Servers) {
		return cluster, errors.New("load cluster: notification stream has the wrong replica count")
	}
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := bus.CreateCopiedBucket(readyCtx, w.conn, w.legacy, bucket, len(w.opts.Servers)); err != nil {
			return cluster, fmt.Errorf("load cluster: create bucket %s: %w", bucket, err)
		}
		w.knowStream(authKVStream + bucket)
	}
	if w.labels != nil {
		w.tracker.onEnvelope = w.offerStored
	}
	return cluster, nil
}

func (w *loadWorkload) natsURL(server WorkloadServer, user string) string {
	address := url.URL{Scheme: "nats", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(server.ClientPort)), User: url.UserPassword(user, w.secret)}
	return address.String()
}

func (w *loadWorkload) natsURLs(user string) string {
	urls := make([]string, 0, len(w.opts.Servers))
	for _, server := range w.opts.Servers {
		urls = append(urls, w.natsURL(server, user))
	}
	return strings.Join(urls, ",")
}

func (w *loadWorkload) connectSession(id string) (*nats.Conn, error) {
	w.programMu.RLock()
	user, ok := w.auth.User("session-" + id)
	w.programMu.RUnlock()
	if !ok && w.broker != nil && w.broker.Revoked(id) {
		return nil, errCredentialRevoked
	}
	if !ok {
		return nil, fmt.Errorf("load workload: no authorization for session %s", id)
	}
	return nats.Connect(w.natsURLs(user.Name), nats.Name(sessionConnectionName(id)), nats.Timeout(5*time.Second))
}

func (w *loadWorkload) admits(id string) ([]string, error) {
	var admitting []string
	for _, server := range w.opts.Servers {
		conn, err := nats.Connect(w.natsURL(server, "session-"+id), nats.Name(sessionConnectionName(id)), nats.Timeout(driveRequestWait), nats.NoReconnect())
		switch {
		case err == nil:
			conn.Close()
			admitting = append(admitting, server.Name)
		case !strings.Contains(strings.ToLower(err.Error()), nats.AUTHORIZATION_ERR):
			return admitting, fmt.Errorf("load cluster: %s neither admits nor refuses the credential of session %s: %w", server.Name, id, err)
		}
	}
	return admitting, nil
}

func (w *loadWorkload) applyAuth(ctx context.Context, e *EventContext, next AuthClusterSpec) error {
	w.authReloadMu.Lock()
	defer w.authReloadMu.Unlock()
	defer e.reloading()()
	if err := WriteAuthDir(filepath.Join(w.oc.WorkDir, "nats", "auth"), next); err != nil {
		return err
	}
	w.programMu.Lock()
	w.auth = next
	w.programMu.Unlock()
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
		if err := w.awaitConfigLoad(ctx, server, before); err != nil {
			return err
		}
	}
	return nil
}

func (w *loadWorkload) awaitConfigLoad(ctx context.Context, server WorkloadServer, before time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, w.nodeLostAfter())
	defer cancel()
	for {
		after, err := w.serverConfigLoadTime(ctx, server)
		if err != nil {
			return err
		}
		if after.After(before) {
			return nil
		}
		if err := workloadSleep(ctx, 20*time.Millisecond); err != nil {
			return fmt.Errorf("load cluster: wait for %s authorization reload: %w", server.Name, err)
		}
	}
}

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
	w.broker, err = NewBrokerStandIn(BrokerStandInConfig{BearerToken: w.apiToken, Identities: identities, ProjectRepos: map[string][]string{workloadProject: {"example/load"}}})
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

type programStart struct {
	program     RunProgram
	generation  RunGeneration
	build       BuildSpec
	machineID   string
	host, port  string
	natsURLs    string
	listenerURL string
	observed    bool
	identity    map[string]string
}

func (w *loadWorkload) programSettings(s programStart) map[string]*string {
	where := func(given bool, value string) *string {
		if !given {
			return nil
		}
		return &value
	}
	listener := s.program.Program == programListener
	settings := map[string]*string{
		"ENVOY_MACHINE_ID": &s.machineID, "ENVOY_INSTANCE_ID": &s.generation.InstanceID,
		"ENVOY_INBOX_PREFIX": &s.generation.InboxPrefix, "DISPATCH_NATS_INBOX_PREFIX": &s.generation.InboxPrefix,
		"NATS_URLS": &s.natsURLs, "ENVOY_NATS_URLS": &s.natsURLs,
		bus.AllowRemoteEnvVar: nil, bus.SOCKS5ProxyEnvVar: nil,
		"ENVOY_NATS_REPLICAS": new(strconv.Itoa(len(w.opts.Servers))), "ENVOY_API_TOKEN": &w.apiToken,
		"ENVOY_LISTEN_HOST": &s.host, "PORT": &s.port, "ENVOY_PROFILE_PORT": new("0"),
		"ENVOY_WEBHOOKS": new("github,slack"), "ENVOY_GITHUB_WEBHOOK_SECRET": &w.webhookSecret,
		"ENVOY_SLACK_SIGNING_SECRET": &w.webhookSecret, "ENVOY_VERDICT_APP_ID": new("1"), "ENVOY_REVIEWER_APP_ID": new("1"),
		"ENVOY_AGENT_SECRETS_URL": &w.brokerURL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": &w.brokerFile,
		"DISPATCH_AGENT_SECRETS_URL": nil, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": nil,
		"ENVOY_PUBLIC_URL":     new("http://" + s.generation.Address),
		"DISPATCH_LISTEN_HOST": &s.host, "DISPATCH_PORT": &s.port, "DATABASE_URL": &w.dsn,
		"DISPATCH_AGENT_TOKEN": &w.apiToken, "DISPATCH_IDENTITY": new("header:X-Dispatch-User"),
		"DISPATCH_IDENTITY_HEADER_TRUSTED": new("1"), "DISPATCH_SIGNING_KEY": &w.secret,
		"DISPATCH_PROJECT_OWNER_FALLBACK": new(workloadPerson),
		"ENVOY_TOKEN":                     &w.apiToken, "HOME": new(w.home(s.generation)),
		"ENVOY_URL":                    where(s.listenerURL != "", s.listenerURL),
		"ENVOY_EDGE_PROJECTS":          where(s.program.Edge, workloadProject),
		DefaultRelayLogSetting:         where(listener, "1"),
		listenerObservationAddrSetting: where(listener && s.observed && slices.Contains(s.build.Tags, observationBuildTag), "127.0.0.1:0"),
	}
	for _, name := range identitySettings {
		value, given := s.identity[name]
		settings[name] = where(given, value)
	}
	return settings
}

func driverOwnedSettings() []string {
	return slices.Collect(maps.Keys((&loadWorkload{oc: &ObserverContext{}}).programSettings(programStart{})))
}

func (w *loadWorkload) newProgramStart(program RunProgram, generation RunGeneration, build BuildSpec, machineID string) (programStart, error) {
	host, port, err := net.SplitHostPort(generation.Address)
	if err != nil {
		return programStart{}, err
	}
	start := programStart{program: program, generation: generation, build: build, machineID: machineID, host: host, port: port,
		natsURLs: w.natsURLs(generation.NATSUser), observed: w.driver().observed()}
	for _, existing := range w.oc.Run.Run.Programs {
		if existing.Program == programListener && !existing.Edge && len(existing.Generations) > 0 {
			start.listenerURL = "http://" + existing.Generations[0].Address
			break
		}
	}
	return start, nil
}

func (w *loadWorkload) programEnv(start programStart) (base []string, env map[string]string) {
	driver, edge := w.programSettings(start), start.program.Edge
	env = nonNilMap(maps.Clone(start.build.Settings))
	base = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		_, owned := driver[key]
		return owned || edge && edgeRefuses(key)
	})
	for name, value := range driver {
		if value != nil {
			env[name] = *value
		} else if !slices.Contains(runFileSettings[start.program.Program], name) {
			delete(env, name)
		}
	}
	if edge {
		maps.DeleteFunc(env, func(key, _ string) bool {
			return edgeRefuses(key) || key == "ENVOY_REVIEWER_APP_ID" || key == "ENVOY_VERDICT_APP_ID"
		})
	}
	return base, env
}

func (w *loadWorkload) startProgram(ctx context.Context, program RunProgram, generation RunGeneration) (ReplicaProcess, error) {
	user, ok := w.auth.User(generation.NATSUser)
	if !ok {
		return ReplicaProcess{}, fmt.Errorf("load workload: no generation user for %s", generation.InstanceID)
	}
	build, _ := buildFor(w.oc.Run.Builds, program.Program, "")
	start, err := w.newProgramStart(program, generation, build, user.MachineID)
	if err != nil {
		return ReplicaProcess{}, err
	}
	start.identity = w.identity[program.Program]
	fields := map[string]any{"mode": program.Mode, "machine_id": user.MachineID, "edge": program.Edge}
	if program.Program == programListener {
		urls, interposed, err := w.interposeNATS(ctx, program, generation)
		if err != nil {
			return ReplicaProcess{}, err
		}
		if interposed != "" {
			start.natsURLs, fields["interposed_nats_url"] = urls, interposed
		}
	}
	base, env := w.programEnv(start)
	w.programMu.Lock()
	w.clients[generation.InstanceID] = &listenerclient.Client{URL: "http://" + generation.Address, Token: w.apiToken, HTTP: w.opts.HTTP}
	w.programMu.Unlock()
	if program.Program == programDispatch {
		w.dispatchURL = "http://" + generation.Address
	}
	replica, child, err := w.launch(ctx, program, generation, base, env, fields, nil)
	if child != nil && program.Program == programListener {
		w.labels.started(generation.InstanceID, strings.TrimSpace(env["ENVOY_MACHINE_ID"]))
	}
	return replica, err
}

func edgeRefuses(name string) bool {
	switch name {
	case "ENVOY_API_TOKEN", "ENVOY_DISPATCH_PRINCIPAL", "ENVOY_WEBHOOKS", "ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_SLACK_SIGNING_SECRET":
		return true
	}
	return strings.HasPrefix(name, "ENVOY_OIDC_")
}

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

func (w *loadWorkload) home(generation RunGeneration) string {
	return filepath.Join(w.oc.WorkDir, "home-"+generation.InstanceID)
}

func (w *loadWorkload) launch(ctx context.Context, program RunProgram, generation RunGeneration, base []string, values map[string]string, fields map[string]any, ready func(*ProcessSpool) (map[string]any, error)) (ReplicaProcess, *ProcessSpool, error) {
	if err := os.MkdirAll(values["HOME"], 0o700); err != nil {
		return ReplicaProcess{}, nil, err
	}
	cmd := w.opts.Command(ctx, filepath.Join(w.oc.WorkDir, "builds", program.Program))
	cmd.Env = workloadEnv(base, values)
	cmd.Dir = w.oc.WorkDir
	w.sampleMu.Lock()
	started := time.Now().UTC()
	child, err := w.oc.Recorder.StartChild(context.WithoutCancel(ctx), program.Program, generation.InstanceID, cmd)
	if err == nil {
		w.measureChild(generation.InstanceID, "program", child)
	}
	w.sampleMu.Unlock()
	if err != nil {
		return ReplicaProcess{}, nil, err
	}
	entry := map[string]any{
		"program": program.Program, "measured": true, "instance_id": generation.InstanceID,
		"address": generation.Address, "inbox_prefix": generation.InboxPrefix, "nats_user": generation.NATSUser,
		"account": AccountENVOY, "pid": child.PID(), "started_at": started, "ended_at": nil,
		"build": program.Program, "r7_process_id": nil, "connection_names": []string{},
	}
	maps.Copy(entry, fields)
	w.recordMu.Lock()
	w.programs = append(w.programs, entry)
	w.recordMu.Unlock()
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
	return replica, child, w.emit(ctx, processStartRow, entry)
}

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
			case path == "/readyz" && response.StatusCode == http.StatusNotFound:
				path = "/healthz"
				continue
			case response.StatusCode/100 != 2:
			case program == programDispatch:
				var health struct {
					OK   bool `json:"ok"`
					NATS bool `json:"nats"`
				}
				if json.Unmarshal(body, &health) == nil && health.OK && health.NATS {
					return nil
				}
			case path == "/healthz" && !listenerHealthy(body):
			default:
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

func listenerHealthy(body []byte) bool {
	var health struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(body, &health) == nil && health.Status == listenerwire.HealthHealthy
}

const probeRole = workloadProject + ".probe"

const probeConnectionName = "envoy-probe"

func probeSessionID(instanceID string) string { return "probe-" + instanceID }

func probeSenderID(instanceID string) string { return probeSessionID(instanceID) + "-sender" }

func probeSessionsValid(instanceID string) bool {
	for _, id := range []string{probeSessionID(instanceID), probeSenderID(instanceID)} {
		if _, ok := bus.SessionConsumerName(id); !ok || !natsgrant.SessionToken(id) {
			return false
		}
	}
	return true
}

var probeResourceSettings = []string{
	probe.ListenerURLSetting, probe.NATSURLsSetting, probe.MetricsAddrSetting, probe.ControlAddrSetting,
	probe.TokenFileSetting, probe.SessionSetting, probe.SenderSetting, probe.RoleSetting,
}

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
	Current() (ProbeGeneration, bool)
	Generations() []ProbeGeneration
	Kill(ctx context.Context) (ProbeGeneration, error)
	StartNext(ctx context.Context) (ProbeGeneration, error)
}

type workloadProbe struct {
	work    *loadWorkload
	program RunProgram

	mu          sync.Mutex
	generations []ProbeGeneration
}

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

func (p *workloadProbe) current() (ProbeGeneration, bool) {
	if n := len(p.generations); n > 0 {
		if g := p.observed(n - 1); g.EndedAt == nil {
			return g, true
		}
	}
	return ProbeGeneration{}, false
}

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
	replicas, replica := workloadReplicas{work: p.work}, ReplicaProcess{InstanceID: g.InstanceID, Address: g.MetricsAddress}
	if err := replicas.SampleProcesses(ctx); err != nil {
		return g, fmt.Errorf("probe control: sample before the kill of probe generation %s: %w", g.InstanceID, err)
	}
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
		g.Spool, g.StartedAt = child, child.Output().StartedAt
		p.generations = append(p.generations, g)
	}
	return g, err
}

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
	values := map[string]string{}
	if build, ok := buildFor(w.oc.Run.Builds, programProbe, ""); ok {
		maps.Copy(values, build.Settings)
		if slices.Contains(build.Tags, observationBuildTag) {
			values[probe.ControlAddrSetting] = "127.0.0.1:0"
		}
	}
	maps.Copy(values, map[string]string{
		probe.ListenerURLSetting: "http://" + listeners[0].Address,
		probe.NATSURLsSetting:    w.natsURLs(generation.NATSUser),
		probe.MetricsAddrSetting: generation.Address,
		probe.TokenFileSetting:   w.probeTokenFile,
		probe.SessionSetting:     g.SessionID,
		probe.SenderSetting:      g.SenderID,
		probe.RoleSetting:        g.Role,
		"HOME":                   w.home(generation),
	})
	base := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(probeResourceSettings, key) || slices.Contains(probeTimingSettings, key)
	})
	return base, values, nil
}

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
	if err != nil {
		return err
	}
	w.dsn = dsn
	postmaster, err := recordedPostmasterPID(w.oc.WorkDir)
	if err != nil {
		return err
	}
	tree, err := newProcessTree(procFiles, postmaster)
	if err != nil {
		return fmt.Errorf("Postgres setup: %w", err)
	}
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	w.postgres = &tree
	w.resources[postgresProgram] = &R3Process{Name: postgresProgram, Kind: postgresProgram, InstanceID: new(postgresProgram), MemorySource: "pss"}
	return nil
}

var procFiles = os.DirFS("/proc")

func (w *loadWorkload) measureChild(id, kind string, child *ProcessSpool) {
	w.programMu.Lock()
	w.children[id] = child
	w.programMu.Unlock()
	w.resources[id] = &R3Process{Name: id, Kind: kind, InstanceID: &id, MemorySource: "rss"}
}

func (w *loadWorkload) samplePostgres() error {
	if w.postgres == nil {
		return nil
	}
	sample, err := w.postgres.sample(procFiles)
	if err != nil {
		return fmt.Errorf("load workload: Postgres: %w", err)
	}
	resource := w.resources[postgresProgram]
	resource.TreeProcesses = max(resource.TreeProcesses, sample.processes)
	return resource.Observe(time.Now().UTC(), sample.memory, w.cpuTime(ProcStat{UTime: sample.ticks}))
}

func (w *loadWorkload) nodeLostAfter() time.Duration {
	return cmp.Or(w.opts.NodeLostAfter, defaultNodeLostAfter)
}

func (w *loadWorkload) node(ctx context.Context, name, command string) (nodeAnswer, error) {
	index := slices.IndexFunc(w.opts.Servers, func(server WorkloadServer) bool { return server.Name == name })
	if index < 0 {
		return nodeAnswer{}, fmt.Errorf("load cluster: no server %s", name)
	}
	dir := w.opts.Servers[index].ControlDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nodeAnswer{}, err
	}
	base := filepath.Join(dir, fmt.Sprintf("driver-%08d", w.nodeID.Add(1)))
	if err := os.WriteFile(base+".next", []byte(command+"\n"), 0o600); err != nil {
		return nodeAnswer{}, err
	}
	if err := os.Rename(base+".next", base+".req"); err != nil {
		return nodeAnswer{}, err
	}
	limit := w.nodeLostAfter()
	ctx, cancel := context.WithTimeoutCause(ctx, limit, errNodeSilent)
	defer cancel()
	for {
		raw, err := os.ReadFile(base + ".done")
		if err == nil {
			var answer nodeAnswer
			if err := json.Unmarshal(raw, &answer); err != nil {
				return answer, err
			}
			if answer.Command != command {
				return answer, errors.New("load cluster: node answered a different command")
			}
			if answer.Error != "" {
				return answer, errors.New(answer.Error)
			}
			return answer, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nodeAnswer{}, err
		}
		if err := workloadSleep(ctx, 20*time.Millisecond); err != nil {
			if errors.Is(context.Cause(ctx), errNodeSilent) {
				err = fmt.Errorf("%w within %s: %w", errNodeSilent, limit, err)
			}
			return nodeAnswer{}, fmt.Errorf("load cluster: %s of %s: %w", command, name, err)
		}
	}
}

const storeConcurrency = 32

type workloadNodes struct{ work *loadWorkload }

func (w *loadWorkload) streamCluster(ctx context.Context) (*nats.ClusterInfo, error) {
	return w.clusterOf(ctx, bus.Stream)
}

func (w *loadWorkload) clusterOf(ctx context.Context, stream string) (*nats.ClusterInfo, error) {
	info, err := w.legacy.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		return nil, namedRequest("read stream "+stream, err)
	}
	return info.Cluster, nil
}

// A server refuses a read of any stream while it sees no leader of the meta group, and of a stream it holds while it
// sees none there, and its refusal can come before the leader's answer. A server that a leader heard from sees that
// leader.
//
// NATS calls a replica without lag current until 10 s after its leader last heard from it. So a server that led when it
// was stopped can name each replica current when it goes on, and then step down at the first answer of a peer with a
// later term.
func ledSince(cluster *nats.ClusterInfo, since time.Duration) bool {
	return cluster != nil && cluster.Leader != "" && !slices.ContainsFunc(cluster.Replicas, func(peer *nats.PeerInfo) bool {
		return !peer.Current || peer.Offline || peer.Active >= since
	})
}

func (w *loadWorkload) metaCluster(ctx context.Context) (*nats.ClusterInfo, error) {
	for _, server := range w.opts.Servers {
		raw, err := w.monitorRead(ctx, server, "/jsz")
		if err != nil {
			return nil, err
		}
		var jsz struct {
			Meta *nats.ClusterInfo `json:"meta_cluster"`
		}
		if err := json.Unmarshal(raw, &jsz); err != nil {
			return nil, fmt.Errorf("read the meta group of %s: %w", server.Name, err)
		}
		if jsz.Meta != nil && jsz.Meta.Leader == server.Name {
			return jsz.Meta, nil
		}
	}
	return nil, errors.New("no server leads the meta group")
}

func awaitLeader(ctx context.Context, group string, since time.Time, read func(context.Context) (*nats.ClusterInfo, error)) error {
	for {
		asked := time.Now()
		readCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		cluster, err := read(readCtx)
		cancel()
		if err == nil && ledSince(cluster, asked.Sub(since)) {
			return nil
		}
		if ended := workloadSleep(ctx, driveLeaderPoll); ended != nil {
			return fmt.Errorf("load cluster: %s has no leader that heard from each replica since the servers went on: %w (last read: %s, %v)", group, ended, workloadRaw(cluster), err)
		}
	}
}

func (w *loadWorkload) awaitLeaders(ctx context.Context, streams []string, since time.Time) error {
	if err := awaitLeader(ctx, "the meta group", since, w.metaCluster); err != nil {
		return err
	}
	for _, stream := range streams {
		if err := awaitLeader(ctx, "stream "+stream, since, func(ctx context.Context) (*nats.ClusterInfo, error) { return w.clusterOf(ctx, stream) }); err != nil {
			return err
		}
	}
	return nil
}

// StreamLeadership reads the stream's leader from its info, and the meta group's from the /jsz of
// the run's first server.
func (n workloadNodes) StreamLeadership(ctx context.Context) (StreamLeadership, error) {
	ctx, cancel := context.WithTimeout(ctx, driveRequestWait)
	defer cancel()
	cluster, err := n.work.streamCluster(ctx)
	if err != nil {
		return StreamLeadership{}, fmt.Errorf("load cluster: read the leader of stream %s: %w", bus.Stream, err)
	}
	if cluster == nil || cluster.Leader == "" {
		return StreamLeadership{}, fmt.Errorf("load cluster: stream %s names no leader", bus.Stream)
	}
	raw, err := n.work.monitorRead(ctx, n.work.opts.Servers[0], "/jsz")
	if err != nil {
		return StreamLeadership{}, fmt.Errorf("load cluster: read the leader of the meta group: %w", err)
	}
	var jsz struct {
		Meta struct {
			Leader string `json:"leader"`
		} `json:"meta_cluster"`
	}
	if err := json.Unmarshal(raw, &jsz); err != nil || jsz.Meta.Leader == "" {
		return StreamLeadership{}, errors.Join(err, errors.New("load cluster: /jsz names no leader of the meta group"))
	}
	return StreamLeadership{Stream: cluster.Leader, Meta: jsz.Meta.Leader}, nil
}

// MoveStreamLeader asks the stream's leader to step down with the server preferred, until that
// server leads and reports every other replica current, for at most leaderMoveBound.
func (n workloadNodes) MoveStreamLeader(ctx context.Context, name string) (string, error) {
	before, err := n.StreamLeadership(ctx)
	if err != nil {
		return "", err
	}
	until := time.Now().Add(leaderMoveBound)
	preferred := workloadRaw(map[string]any{"placement": map[string]string{"preferred": name}})
	if err := n.work.moveLeader(ctx, leaderMoveBound, "stream "+bus.Stream, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, preferred, name, n.work.streamCluster); err != nil {
		return before.Stream, err
	}
	for {
		readCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		cluster, err := n.work.streamCluster(readCtx)
		cancel()
		if err == nil && cluster != nil && cluster.Leader == name && !slices.ContainsFunc(cluster.Replicas, func(peer *nats.PeerInfo) bool { return !peer.Current || peer.Offline }) {
			return before.Stream, nil
		}
		if !time.Now().Before(until) {
			return before.Stream, fmt.Errorf("load cluster: %s does not lead stream %s with every replica current after %s: %s (last error: %v)", name, bus.Stream, leaderMoveBound, workloadRaw(cluster), err)
		}
		if err := workloadSleep(ctx, driveLeaderPoll); err != nil {
			return before.Stream, err
		}
	}
}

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

// WaitServer waits until the server answers its /healthz with 200: it serves clients and has its
// streams and consumers back, which it records in the consumer sampler's kill window.
func (n workloadNodes) WaitServer(ctx context.Context, name string) error {
	index := slices.IndexFunc(n.work.opts.Servers, func(server WorkloadServer) bool { return server.Name == name })
	if index < 0 {
		return fmt.Errorf("load cluster: no server %s", name)
	}
	ctx, cancel := context.WithTimeout(ctx, defaultReadyTimeout)
	defer cancel()
	for {
		_, err := n.work.monitorRead(ctx, n.work.opts.Servers[index], "/healthz")
		if err == nil {
			n.work.servesInKillWindow(name)
			return nil
		}
		if workloadSleep(ctx, streamProbeInterval) != nil {
			return fmt.Errorf("load cluster: %s does not serve again: %w", name, err)
		}
	}
}

// ServerID reads the id of the server's process from its /varz.
func (n workloadNodes) ServerID(ctx context.Context, name string) (string, error) {
	server, err := n.work.server(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, driveRequestWait)
	defer cancel()
	raw, err := n.work.monitorRead(ctx, server, "/varz")
	if err != nil {
		return "", err
	}
	varz, err := ParseVarz(raw)
	if err == nil && varz.ServerID == "" {
		err = fmt.Errorf("load cluster: %s's /varz names no server id", name)
	}
	return varz.ServerID, err
}

const streamProbeInterval = 50 * time.Millisecond

// WaitStreamAccepts publishes a recovery probe every 50 ms until JetStream acknowledges one, and
// answers that one. No probe waits for the one before it, since a publish to a stream with no leader
// can wait out its whole request while a later one is accepted. The first acknowledgement ends the
// probes that still wait for theirs. Each probe is recorded with its own outcome, the refused and
// the ended ones too. A stream that acknowledges none by ctx's deadline, or within leaderMoveBound
// where ctx has none, is an error that says so.
func (n workloadNodes) WaitStreamAccepts(ctx context.Context) (StreamAcceptance, error) {
	type answer struct {
		StreamAcceptance
		err error
	}
	answers := make(chan answer)
	var sent sync.WaitGroup
	defer sent.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ctx, release := limitedRequest(ctx, leaderMoveBound)
	defer release()
	tick := time.NewTicker(streamProbeInterval)
	defer tick.Stop()
	began := time.Now()
	var last error
	for {
		sent.Go(func() {
			at := time.Now()
			asking, cancel := context.WithTimeout(ctx, natsRequestLimit)
			defer cancel()
			err := n.work.publishStored(asking, "notifications.load.recovery", workloadRaw(map[string]string{"kind": "recovery_probe", "marker": harnessdrop.ControlMarker}))
			select {
			case answers <- answer{StreamAcceptance{SentAt: at, AcceptedAt: time.Now()}, err}:
			case <-ctx.Done():
			}
		})
		for due := false; !due; {
			select {
			case first := <-answers:
				if first.err == nil {
					return first.StreamAcceptance, nil
				}
				last = first.err
			case <-ctx.Done():
				return StreamAcceptance{}, fmt.Errorf("load cluster: stream %s accepted no recovery probe in %s: %w (last probe: %v)", bus.Stream, time.Since(began), ctx.Err(), last)
			case <-tick.C:
				due = true
			}
		}
	}
}

func (w *loadWorkload) stepRead(ctx context.Context, client *http.Client, server StepServer, path string) ([]byte, error) {
	if w.opts.ReadStep != nil {
		return w.opts.ReadStep(ctx, server, path)
	}
	index := slices.IndexFunc(w.opts.Servers, func(node WorkloadServer) bool { return node.Name == server.Name })
	if index < 0 {
		return nil, fmt.Errorf("load cluster: no server %s", server.Name)
	}
	port := w.opts.Servers[index].MonitorPort
	if strings.HasPrefix(path, "/debug/pprof/") {
		port = w.opts.Servers[index].ProfPort
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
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

func (w *loadWorkload) stepReads() func(context.Context, StepServer, string) ([]byte, error) {
	var mu sync.Mutex
	cgroups := map[string]func() (nodeAnswer, error){}
	return func(ctx context.Context, server StepServer, path string) ([]byte, error) {
		if w.opts.ReadStep != nil || !slices.Contains(stepNodeFiles, path) {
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
		return answer.file(path), nil
	}
}

func stepReadDelay(knobs map[string]any, name string) (time.Duration, error) {
	value, ok := knobs[name]
	if !ok {
		return 0, nil
	}
	if err := durationKnob(value); err != nil {
		return 0, fmt.Errorf("load workload: knobs.%s: %w", name, err)
	}
	return time.ParseDuration(value.(string))
}

func (w *loadWorkload) collectStep(ctx context.Context, phase string, index int, factor float64, publishAcks, fetches []time.Duration) error {
	collector := StepCollector{Client: w.opts.HTTP, Read: w.stepReads(), StoreRead: w.storeRead,
		PublishAckSamples: publishAcks, FetchSamples: fetches,
		CheckNoAuditSubscribers: w.oc.Run.Run.Audit == nil, ReadAuditSubscribers: true}
	for _, server := range w.opts.Servers {
		collector.Servers = append(collector.Servers, StepServer{Name: server.Name, Accounts: w.auth.Accounts()})
	}
	skew, err := stepReadDelay(w.oc.Run.Run.Knobs, "reads_skew")
	if err != nil {
		return err
	}
	late, err := stepReadDelay(w.oc.Run.Run.Knobs, "reads_response_delay")
	if err != nil {
		return err
	}
	if skew > 0 {
		collector.BeforeRead = func(ctx context.Context, server StepServer, path string) error {
			if server.Name != w.opts.Servers[0].Name || path != "/debug/pprof/heap" {
				return nil
			}
			return workloadSleep(ctx, skew)
		}
	}
	if late > 0 {
		read := collector.Read
		collector.Read = func(ctx context.Context, server StepServer, path string) ([]byte, error) {
			raw, err := read(ctx, server, path)
			if err != nil || server.Name != w.opts.Servers[0].Name || !strings.HasPrefix(path, "/jsz?") || path == jszPagePath(jszPageLimit, 0) {
				return raw, err
			}
			if err := workloadSleep(ctx, late); err != nil {
				return nil, err
			}
			return raw, nil
		}
	}
	step, err := collector.Collect(ctx, phase, index, factor)
	w.steps = append(w.steps, step)
	return errors.Join(err, context.Cause(ctx), w.emit(ctx, "step", step))
}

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
	for _, child := range w.oc.Recorder.runningChildren() {
		if w.resources[child.InstanceID] == nil && !w.unmeasured[child.InstanceID] {
			return fmt.Errorf("load workload: process %s of the run runs, and no sample measures it", child.InstanceID)
		}
	}
	for id, child := range w.children {
		if w.unmeasured[id] {
			continue
		}
		if err := w.sampleChildProcess(child, w.resources[id], os.ReadFile, os.Stat); err != nil {
			return err
		}
	}
	if err := w.samplePostgres(); err != nil {
		return err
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
	type serverRead struct {
		varz   []byte
		answer nodeAnswer
		err    error
		lost   bool
	}
	reads := make([]serverRead, len(w.opts.Servers))
	var asked sync.WaitGroup
	for i, server := range w.opts.Servers {
		asked.Go(func() {
			if w.opts.StartCluster != nil {
				reads[i].varz, reads[i].err = w.stepRead(ctx, w.opts.HTTP, StepServer{Name: server.Name}, "/varz")
				return
			}
			reads[i].answer, reads[i].err = w.node(ctx, server.Name, "read-cgroup")
			reads[i].lost = errors.Is(reads[i].err, errNodeSilent)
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
	return w.emit(ctx, processSampleRow, w.processSnapshot())
}

func (w *loadWorkload) recordContainer(name string, answer nodeAnswer, lost bool) error {
	resource := w.resources[name]
	if lost {
		var container NATSContainer
		if resource.Container != nil {
			container = *resource.Container
		}
		container.LostAt = new(time.Now().UTC())
		resource.Container = &container
		err := fmt.Errorf("load cluster: %s is lost: its node answered no read-cgroup within %s", name, w.nodeLostAfter())
		if container.ReadAt == nil {
			return fmt.Errorf("%w, and never answered one", err)
		}
		return fmt.Errorf("%w; its container's last %s", err, container.state())
	}
	if answer.At.IsZero() {
		return nil
	}
	container := &NATSContainer{ReadAt: new(answer.At)}
	if answer.Cgroup != nil {
		container.MemoryCurrent = new(answer.Cgroup.MemoryCurrent)
		container.MemoryMax, container.MemoryEvents = answer.Cgroup.MemoryMax, answer.Cgroup.MemoryEvents
		container.IOStat, container.IOPressure = answer.Cgroup.IOStat, answer.Cgroup.IOPressure
	}
	if answer.Proc != nil {
		container.GoMemLimit = answer.Proc.GoMemLimit
	}
	if answer.Disk != "" {
		disk, err := ParseDiskLine(answer.Disk)
		if err != nil {
			return fmt.Errorf("load cluster: %s: %w", name, err)
		}
		container.Disk = disk
	}
	resource.Container = container
	if container.MemoryEvents["oom_kill"] == 0 {
		return nil
	}
	err := fmt.Errorf("load cluster: %s was OOM-killed: its container's %s; server running %t, PID %d", name, container.state(), answer.Running, answer.PID)
	if answer.Error != "" {
		err = fmt.Errorf("%w; its node: %s", err, answer.Error)
	}
	return err
}

type serverProcessSample struct {
	pid             int
	start           uint64
	ticks           uint64
	retired         uint64
	lastAt          time.Time
	restartExpected bool
}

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
		resource.observeMemory(answer.At, answer.Cgroup.MemoryCurrent)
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

func (w *loadWorkload) cpuTime(stat ProcStat) time.Duration {
	return time.Duration(stat.UTime+stat.STime) * time.Second / time.Duration(w.hz)
}

func (w *loadWorkload) processSnapshot() []R3Process {
	processes := make([]R3Process, 0, len(w.resources))
	for _, resource := range w.resources {
		processes = append(processes, *resource)
	}
	slices.SortFunc(processes, func(a, b R3Process) int { return strings.Compare(a.Name, b.Name) })
	return processes
}

type consumerSampleRecord struct {
	ConsumerReadRecord
	Source       string                     `json:"source"`
	Pages        []consumerPageRecord       `json:"pages"`
	DirectReads  []consumerDirectReadRecord `json:"direct_reads"`
	JszRounds    int                        `json:"jsz_rounds,omitempty"`
	JszReads     []consumerJszRead          `json:"jsz_reads,omitempty"`
	RestartReads []consumerRestartRead      `json:"restart_reads,omitempty"`
	KillWindow   *consumerKillWindow        `json:"kill_window,omitempty"`
}

type consumerKillWindow struct {
	Killed     []string        `json:"killed"`
	StartedAt  time.Time       `json:"started_at"`
	EndedAt    *time.Time      `json:"ended_at"`
	Restarted  []killedRestart `json:"restarted,omitempty"`
	SoleCopies []soleCopy      `json:"sole_copies,omitempty"`
}

type soleCopy struct {
	Stream string `json:"stream"`
	Name   string `json:"name"`
	Server string `json:"server"`
}

type killedRestart struct {
	Server      string     `json:"server"`
	RestartedAt time.Time  `json:"restarted_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
	ServesAt    *time.Time `json:"serves_at"`
}

type consumerRestartRead struct {
	Server string    `json:"server"`
	Read   TimedRead `json:"read"`
}

type consumerJszRead struct {
	Server string      `json:"server"`
	Pages  []TimedRead `json:"pages"`
	Error  *string     `json:"error"`
}

type consumerPageRecord struct {
	Request       string            `json:"request"`
	Stream        string            `json:"stream"`
	Total         int               `json:"total"`
	Offset        int               `json:"offset"`
	Limit         int               `json:"limit"`
	ConsumerInfos int               `json:"consumer_infos"`
	Missing       []string          `json:"missing"`
	Offline       map[string]string `json:"offline"`
	Raw           *ObjectRef        `json:"raw"`
	Error         string            `json:"error,omitempty"`
}

type consumerDirectReadRecord struct {
	Request string     `json:"request"`
	Stream  string     `json:"stream"`
	Name    string     `json:"name"`
	Gone    bool       `json:"gone"`
	Raw     *ObjectRef `json:"raw"`
	Error   string     `json:"error,omitempty"`
}

type sampleMissed struct{ error }

func (m sampleMissed) Unwrap() error { return m.error }

func isSampleMissed(err error) bool {
	_, missed := errors.AsType[sampleMissed](err)
	return missed
}

type sampleReplies struct {
	w       *loadWorkload
	ctx     context.Context
	writing sync.WaitGroup
	mu      sync.Mutex
	err     error
	slots   chan struct{}
}

const sampleReplyWriters = 16

func (r *sampleReplies) store(server, request, path string, raw []byte, done func(ref *ObjectRef, failure string)) {
	if r.slots == nil {
		r.slots = make(chan struct{}, sampleReplyWriters)
	}
	r.slots <- struct{}{}
	name := r.w.readName(server, path)
	r.writing.Go(func() {
		defer func() { <-r.slots }()
		ref, err := r.w.oc.Recorder.Store.InsertOnce(r.ctx, name, octetStream, raw)
		if err != nil {
			r.mu.Lock()
			r.err = errors.Join(r.err, fmt.Errorf("store %s reply: %w", request, err))
			r.mu.Unlock()
			done(nil, err.Error())
			return
		}
		done(&ref, "")
	})
}

func (r *sampleReplies) stored() error {
	r.writing.Wait()
	err := r.err
	r.err = nil
	return err
}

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
		survivors, err = w.readSurvivors(ctx, readCtx, window)
	}
	ended := time.Now()
	duration := ended.Sub(start)
	if err == nil {
		err = readCtx.Err()
		if deadline, _ := readCtx.Deadline(); err == nil && (!ended.Before(deadline) || duration >= bus.RequestTimeout) {
			err = context.DeadlineExceeded
		}
	}
	named := survivors.consumers
	if window == nil {
		named = read.consumers
	}
	if err == nil {
		w.observeConsumers(read, survivors, window != nil)
		if window == nil {
			w.keepSoleCopies(read.soleCopies)
		}
		for stream := range named {
			w.knowStream(stream)
		}
	}
	durationMS := float64(duration) / float64(time.Millisecond)
	cancel()
	at := ended.UTC()
	record := consumerSampleRecord{ConsumerReadRecord: ConsumerReadRecord{At: at, Values: read.values, StartedAt: start.UTC(),
		DurationMS: &durationMS, Requests: read.requests}, Source: "api", Pages: make([]consumerPageRecord, 0, len(read.pages)),
		DirectReads: make([]consumerDirectReadRecord, 0, len(read.directReads))}
	replies := sampleReplies{w: w, ctx: ctx}
	for i := range read.requests {
		request := &read.requests[i]
		for j := range request.SendRecords {
			if send := &request.SendRecords[j]; send.reply != nil {
				replies.store("cluster", request.Name, request.object, send.reply, func(ref *ObjectRef, failure string) { send.Raw, send.Error = ref, failure })
			}
		}
	}
	storageErr := replies.stored()
	used := func(slot int) (*ObjectRef, string) {
		send := read.requests[slot].SendRecords[read.requests[slot].used]
		return send.Raw, send.Error
	}
	for _, page := range read.pages {
		evidence := consumerPageRecord{Request: page.request, Stream: page.stream, Total: page.Total, Offset: page.Offset, Limit: page.Limit,
			ConsumerInfos: len(page.Consumers), Missing: page.Missing, Offline: page.Offline}
		evidence.Raw, evidence.Error = used(page.slot)
		record.Pages = append(record.Pages, evidence)
	}
	for _, info := range read.directReads {
		evidence := consumerDirectReadRecord{Request: info.request, Stream: info.stream, Name: info.name, Gone: info.gone}
		evidence.Raw, evidence.Error = used(info.slot)
		record.DirectReads = append(record.DirectReads, evidence)
	}
	if window != nil {
		if err == nil && survivors.led {
			w.closeKillWindow()
			window.EndedAt = &survivors.answered
		}
		record.Source, record.KillWindow, record.JszRounds, record.Values = "jsz", window, survivors.rounds, survivors.values()
		for _, answer := range survivors.reads {
			evidence := consumerJszRead{Server: answer.server, Pages: make([]TimedRead, 0, len(answer.pages))}
			if answer.err != nil {
				text := answer.err.Error()
				evidence.Error = &text
			}
			for i, page := range answer.pages {
				evidence.Pages = append(evidence.Pages, page.read)
				if page.raw != nil {
					replies.store(answer.server, answer.server+" "+page.read.Path, page.read.Path, page.raw, evidence.Pages[i].stored)
				}
			}
			record.JszReads = append(record.JszReads, evidence)
		}
		record.RestartReads = make([]consumerRestartRead, len(survivors.restarts))
		for i, restart := range survivors.restarts {
			record.RestartReads[i] = consumerRestartRead{Server: restart.server, Read: restart.read}
			if restart.raw != nil {
				replies.store(restart.server, restart.server+" /varz", "/varz", restart.raw, record.RestartReads[i].Read.stored)
			}
		}
		storageErr = errors.Join(storageErr, replies.stored())
	}
	if err != nil {
		record.Error = err.Error()
	}
	var value any = record
	var last json.RawMessage
	if w.driver().observed() {
		last = workloadRaw(record)
		value = last
	}
	count := consumerCount{At: at, Missed: err != nil, Consumers: named}
	if !previous.IsZero() {
		count.GapS = new(start.Sub(previous).Seconds())
	}
	w.recordMu.Lock()
	w.consumerReads.add(count)
	w.consumerCounts = append(w.consumerCounts, count)
	if last != nil {
		w.lastConsumers = last
	}
	w.recordMu.Unlock()
	failed := errors.Join(storageErr, w.emit(context.WithoutCancel(ctx), consumersRow, value))
	if _, unlisted := errors.AsType[streamsUnlisted](err); err != nil && !unlisted && failed == nil && ctx.Err() == nil {
		return start, sampleMissed{err}
	}
	return start, errors.Join(err, failed)
}

type streamsUnlisted []string

func (s streamsUnlisted) Error() string {
	return "the cluster lists no stream " + strings.Join(s, ", ") + ", which the run made or read before"
}

func (w *loadWorkload) knowStream(name string) {
	w.streamsMu.Lock()
	defer w.streamsMu.Unlock()
	if at, known := slices.BinarySearch(w.streams, name); !known {
		w.streams = slices.Insert(w.streams, at, name)
	}
}

func (w *loadWorkload) knownStreams() []string {
	w.streamsMu.Lock()
	defer w.streamsMu.Unlock()
	return slices.Clone(w.streams)
}

func (w *loadWorkload) knownBuckets() []string {
	var buckets []string
	for _, stream := range w.knownStreams() {
		if bucket, ok := strings.CutPrefix(stream, authKVStream); ok {
			buckets = append(buckets, bucket)
		}
	}
	return buckets
}

func (w *loadWorkload) unlistedStreams(listed func(stream string) bool) error {
	if gone := slices.DeleteFunc(w.knownStreams(), listed); len(gone) > 0 {
		return streamsUnlisted(gone)
	}
	return nil
}

func (w *loadWorkload) keepSoleCopies(copies []soleCopy) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	w.soleCopies = copies
}

func (w *loadWorkload) openKillWindow(server string) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil {
		w.killWindow = &consumerKillWindow{StartedAt: time.Now().UTC()}
	}
	w.killWindow.Killed = append(w.killWindow.Killed, server)
	w.killWindow.Restarted = slices.DeleteFunc(w.killWindow.Restarted, func(r killedRestart) bool { return r.Server == server })
	for _, sole := range w.soleCopies {
		if sole.Server == server && !slices.Contains(w.killWindow.SoleCopies, sole) {
			w.killWindow.SoleCopies = append(w.killWindow.SoleCopies, sole)
		}
	}
	if w.windowOpens != nil {
		close(w.windowOpens)
	}
	w.windowOpens = make(chan struct{})
}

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
	window.Killed, window.Restarted, window.SoleCopies = slices.Clone(window.Killed), slices.Clone(window.Restarted), slices.Clone(window.SoleCopies)
	return &window, w.windowOpens
}

func (w *loadWorkload) closeKillWindow() {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	w.killWindow = nil
}

func (w *loadWorkload) restartedInKillWindow(server string) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil || !slices.Contains(w.killWindow.Killed, server) {
		return
	}
	w.killWindow.Restarted = append(w.killWindow.Restarted, killedRestart{Server: server, RestartedAt: time.Now().UTC()})
}

func (w *loadWorkload) servesInKillWindow(server string) {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	if w.killWindow == nil {
		return
	}
	for i := range w.killWindow.Restarted {
		if restart := &w.killWindow.Restarted[i]; restart.Server == server && restart.ServesAt == nil {
			restart.ServesAt = new(time.Now().UTC())
		}
	}
}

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

type killWindowRead struct {
	answers   []jszServerAnswer
	reads     []jszServerAnswer
	rounds    int
	restarts  []restartReply
	consumers map[string]int
	led       bool
	answered  time.Time
}

type streamConsumer struct{ stream, name string }

type jszServerAnswer struct {
	server string
	pages  []jszPageReply
	parsed []JszPage
	err    error
	ended  bool
}

type jszPageReply struct {
	read TimedRead
	raw  []byte
}

type jszServerRead struct {
	mu     sync.Mutex
	answer jszServerAnswer
}

type restartReply struct {
	server string
	read   TimedRead
	raw    []byte
}

type restartRead struct {
	mu    sync.Mutex
	reply restartReply
}

const jszReadAgain = 250 * time.Millisecond

var errConsumerUnnamed = errors.New("consumer sample incomplete")

func (w *loadWorkload) readSurvivors(caller, ctx context.Context, window *consumerKillWindow) (killWindowRead, error) {
	read, err := w.readKillWindow(caller, ctx, window)
	read.reads, read.rounds = read.answers, 1
	for errors.Is(err, errConsumerUnnamed) && workloadSleep(ctx, jszReadAgain) == nil {
		again, againErr := w.readKillWindow(caller, ctx, window)
		again.reads, again.rounds = slices.Concat(read.reads, again.answers), read.rounds+1
		again.restarts = slices.Concat(read.restarts, again.restarts)
		if againErr != nil && !errors.Is(againErr, errConsumerUnnamed) {
			read.reads, read.rounds, read.restarts = again.reads, again.rounds, again.restarts
			return read, errors.Join(err, againErr)
		}
		read, err = again, againErr
	}
	return read, err
}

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
	counted, named := map[string]int{}, map[string]int{}
	leaders := map[streamConsumer]string{}
	for _, answer := range result.answers {
		for _, page := range answer.parsed {
			for _, account := range page.AccountDetails {
				for _, stream := range account.Streams {
					counted[stream.Name] = max(counted[stream.Name], stream.State.ConsumerCount)
					for _, consumer := range stream.Consumers {
						leader := ""
						if consumer.Cluster != nil {
							leader = consumer.Cluster.Leader
						}
						key := streamConsumer{stream.Name, consumer.Name}
						before, again := leaders[key]
						if !again {
							named[stream.Name]++
						}
						if again && before != leader {
							leader = ""
						}
						leaders[key] = leader
					}
				}
			}
		}
	}
	if err := w.unlistedStreams(func(stream string) bool { _, held := counted[stream]; return held }); err != nil {
		return result, fmt.Errorf("consumer sample incomplete: the surviving servers' /jsz: %w", err)
	}
	for _, stream := range slices.Sorted(maps.Keys(counted)) {
		if named[stream] < counted[stream] {
			return result, fmt.Errorf("%w: the /jsz answers together name %d consumers of stream %s, and an answer counts %d", errConsumerUnnamed, named[stream], stream, counted[stream])
		}
		counted[stream] = named[stream]
	}
	result.consumers, result.led = counted, true
	for _, leader := range leaders {
		result.led = result.led && slices.Contains(live, leader)
	}
	for _, sole := range window.SoleCopies {
		result.led = result.led && slices.ContainsFunc(window.Restarted, func(r killedRestart) bool { return r.Server == sole.Server && r.ServesAt != nil })
	}
	return result, nil
}

var jszNull = json.RawMessage("null")

var errRestartReadUnanswered = errors.New("no answer when the sample's /jsz reads ended")

var errOtherJszReadFailed = errors.New("another /jsz read of the sample failed")

func (r killWindowRead) values() []any {
	type entry struct {
		streamConsumer
		value json.RawMessage
	}
	var entries []entry
	seen := map[streamConsumer]bool{}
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
			if page.raw == nil || json.Unmarshal(page.raw, &reply) != nil {
				continue
			}
			for _, account := range reply.Accounts {
				for _, stream := range account.Streams {
					for _, raw := range stream.Consumers {
						var fields map[string]json.RawMessage
						key := streamConsumer{stream: stream.Name}
						if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["name"], &key.name) != nil || key.name == "" || seen[key] {
							continue
						}
						seen[key] = true
						fields["num_pending"], fields["num_waiting"] = jszNull, jszNull
						var cluster map[string]json.RawMessage
						if json.Unmarshal(fields["cluster"], &cluster) == nil && cluster != nil {
							cluster["leader"] = jszNull
							fields["cluster"] = workloadRaw(cluster)
						}
						entries = append(entries, entry{key, workloadRaw(fields)})
					}
				}
			}
		}
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return cmp.Or(strings.Compare(a.stream, b.stream), strings.Compare(a.name, b.name))
	})
	values := make([]any, 0, len(entries))
	for _, e := range entries {
		values = append(values, e.value)
	}
	return values
}

func consumerAnswered(err error) bool {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout),
		errors.Is(err, bus.ErrRequestLostWithConnection), errors.Is(err, bus.ErrReconnecting),
		errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrDisconnected), errors.Is(err, nats.ErrConnectionReconnecting):
		return false
	}
	return true
}

const consumerListLimit = 256

func consumerListPages(total int) int {
	return (total + consumerListLimit - 1) / consumerListLimit
}

type consumerRead struct {
	values      []any
	requests    []ConsumerReadRequest
	pages       []*consumerListPage
	directReads []*consumerInfoReply
	consumers   map[string]int
	soleCopies  []soleCopy
}

type consumerAnswer struct {
	slot   int
	send   int
	at     time.Time
	reply  []byte
	names  *streamNamesReply
	stream *streamInfoReply
	page   *consumerListPage
	info   *consumerInfoReply
	err    error
}

type streamNamesReply struct {
	Total   int                 `json:"total"`
	Streams []string            `json:"streams"`
	Error   *jetstream.APIError `json:"error"`
}

type streamInfoReply struct {
	State struct {
		Consumers int `json:"consumer_count"`
	} `json:"state"`
	Error *jetstream.APIError `json:"error"`
}

const consumerListGather = 4 * time.Second

const consumerListResendAfter = consumerListGather + time.Second

const consumerInfoResendEvery = time.Second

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
			message, err := requestNATS(sendCtx, w.conn, q.subject, q.body)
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
	ask := func(name, stream, object, subject string, body []byte, again time.Duration, every bool, decode func([]byte) consumerAnswer) {
		read.requests = append(read.requests, ConsumerReadRequest{Name: name, Stream: stream, StartedAt: time.Now().UTC(), object: object})
		queries = append(queries, query{subject: subject, body: body, again: again, every: every, decode: decode})
		waiting++
		send(len(read.requests) - 1)
	}
	ask("STREAM.NAMES", "", "consumer-stream-names.json", "$JS.API.STREAM.NAMES", nil, consumerInfoResendEvery, true, func(data []byte) consumerAnswer {
		names := &streamNamesReply{}
		err := json.Unmarshal(data, names)
		if err == nil && names.Error != nil {
			err = names.Error
		}
		return consumerAnswer{names: names, err: err}
	})
	ask("STREAM.INFO", bus.Stream, "consumer-stream-info.json", "$JS.API.STREAM.INFO."+bus.Stream, nil, consumerInfoResendEvery, true, func(data []byte) consumerAnswer {
		stream := &streamInfoReply{}
		err := json.Unmarshal(data, stream)
		if err == nil && stream.Error != nil {
			err = stream.Error
		}
		return consumerAnswer{stream: stream, err: err}
	})
	listAgain := cmp.Or(w.listResendAfter, consumerListResendAfter)
	requested := map[string]int{}
	requestPages := func(stream string, through int) {
		for ; requested[stream] < through; requested[stream]++ {
			offset := requested[stream] * consumerListLimit
			name := fmt.Sprintf("CONSUMER.LIST offset %d", offset)
			ask(name, stream, fmt.Sprintf("consumer-list-%s-offset-%d.json", stream, offset), "$JS.API.CONSUMER.LIST."+stream, fmt.Appendf(nil, `{"offset":%d}`, offset), listAgain, false, func(data []byte) consumerAnswer {
				page := &consumerListPage{request: name, stream: stream, offset: offset}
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
	readInfo := func(stream, consumer string) {
		name := "CONSUMER.INFO " + consumer
		ask(name, stream, fmt.Sprintf("consumer-info-%s-%s.json", stream, consumer), "$JS.API.CONSUMER.INFO."+stream+"."+consumer, nil, consumerInfoResendEvery, true, func(data []byte) consumerAnswer {
			info := &consumerInfoReply{request: name, stream: stream, name: consumer}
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
	direct := map[streamConsumer]bool{}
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
					ended = append(ended, fmt.Errorf("%s: no answer when the sample ended: %w", request.of(), ctx.Err()))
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
			return read.collect(), errors.Join(incomplete, fmt.Errorf("%s: %w", request.of(), answer.err))
		}
		if answer.names != nil {
			listed := answer.names.Streams
			if err := w.unlistedStreams(func(stream string) bool { return slices.Contains(listed, stream) }); err != nil {
				return read.collect(), errors.Join(incomplete, fmt.Errorf("consumer sample incomplete: %w", err))
			}
			if answer.names.Total > len(listed) {
				return read.collect(), errors.Join(incomplete, fmt.Errorf("consumer sample incomplete: STREAM.NAMES names %d of %d streams", len(listed), answer.names.Total))
			}
			for _, stream := range listed {
				if stream != bus.Stream {
					requestPages(stream, 1)
				}
			}
			continue
		}
		if answer.stream != nil {
			requestPages(bus.Stream, max(1, consumerListPages(answer.stream.State.Consumers)))
			continue
		}
		page := answer.page
		if page == nil {
			continue
		}
		if incomplete == nil && len(page.Offline) > 0 {
			incomplete = fmt.Errorf("consumer sample incomplete: %s %s reported offline consumers", page.stream, page.request)
		}
		if page.offset < page.Total && page.positions == 0 {
			return read.collect(), errors.Join(incomplete, fmt.Errorf("consumer sample incomplete: %s %s made no progress toward total %d", page.stream, page.request, page.Total))
		}
		for _, name := range page.Missing {
			if key := (streamConsumer{page.stream, name}); name != "" && !direct[key] {
				direct[key] = true
				readInfo(page.stream, name)
			}
		}
		asked := requested[page.stream]
		if page.offset == (asked-1)*consumerListLimit && (page.positions >= consumerListLimit || page.Total > asked*consumerListLimit) {
			requestPages(page.stream, max(asked+1, consumerListPages(page.Total)))
		}
	}
	return read.collect(), incomplete
}

func (r consumerRead) collect() consumerRead {
	slices.SortFunc(r.pages, func(a, b *consumerListPage) int {
		return cmp.Or(strings.Compare(a.stream, b.stream), cmp.Compare(a.offset, b.offset))
	})
	slices.SortFunc(r.directReads, func(a, b *consumerInfoReply) int {
		return cmp.Or(strings.Compare(a.stream, b.stream), strings.Compare(a.name, b.name))
	})
	r.consumers = map[string]int{}
	seen := map[streamConsumer]bool{}
	named := func(stream string, info *jetstream.ConsumerInfo) int {
		key := streamConsumer{stream, info.Name}
		if seen[key] {
			return 0
		}
		seen[key] = true
		r.values = append(r.values, info)
		if group := info.Cluster; group != nil && group.Leader != "" && len(group.Replicas) == 0 {
			r.soleCopies = append(r.soleCopies, soleCopy{Stream: stream, Name: info.Name, Server: group.Leader})
		}
		return 1
	}
	for _, page := range r.pages {
		consumers := r.consumers[page.stream]
		for _, info := range page.healthy {
			consumers += named(page.stream, info)
		}
		r.consumers[page.stream] = consumers
	}
	for _, info := range r.directReads {
		if info.value != nil {
			r.consumers[info.stream] += named(info.stream, info.value)
		}
	}
	return r
}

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
	stream    string
	offset    int
	healthy   []*jetstream.ConsumerInfo
	positions int
}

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

type consumerInfoReply struct {
	*jetstream.ConsumerInfo
	Error   *jetstream.APIError `json:"error"`
	slot    int
	request string
	stream  string
	name    string
	gone    bool
	value   *jetstream.ConsumerInfo
}

func (w *loadWorkload) probeRoutes(ctx context.Context) error {
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programProbe || len(program.Generations) == 0 {
			continue
		}
		generation := program.Generations[0]
		if w.children[generation.InstanceID] == nil {
			continue
		}
		results, err := ProbeRoutes(ctx, w.opts.HTTP, "http://"+generation.Address, probedRoutes(program.Program))
		if err != nil {
			return err
		}
		questionMap, questionMapErr := "", error(nil)
		if program.Program == programDispatch {
			questionMap, questionMapErr = ResolveQuestionMapRoute(results)
		}
		for _, route := range results {
			w.routes = append(w.routes, map[string]any{"build": program.Program, "method": route.Method,
				"path": route.Path, "status": route.Status, "served": route.Served, "not_served": route.NotServed, "error": nil})
			if route.NotServed && questionMap == "" {
				w.notRun = append(w.notRun, map[string]any{"name": "not_served", "build": program.Program,
					"route": route.Path, "before_counters": w.beforeCounters[program.Program]})
			}
		}
		if questionMapErr != nil && !w.beforeCounters[program.Program] {
			return questionMapErr
		}
		if questionMap != "" {
			w.questionURL = "http://" + generation.Address + questionMap
		}
	}
	return w.emitCited(ctx, routeProbeRow, w.routes)
}

type streamReplicas struct {
	Name     string    `json:"name"`
	Server   string    `json:"server"`
	Replicas int       `json:"replicas"`
	Read     TimedRead `json:"read"`
}

func listedStreams(servers []StepServerReads) []streamReplicas {
	rows := []streamReplicas{}
	for _, server := range servers {
		for i, page := range server.Pages {
			for _, account := range page.AccountDetails {
				for _, stream := range account.Streams {
					members := map[string]bool{server.Server: true}
					if stream.Cluster != nil {
						for _, peer := range stream.Cluster.Replicas {
							members[peer.Name] = true
						}
					}
					rows = append(rows, streamReplicas{Name: stream.Name, Server: server.Server, Replicas: len(members), Read: server.JSZPages[i]})
				}
			}
		}
	}
	return rows
}

func (w *loadWorkload) sections(cluster map[string]any) LoadSections {
	w.sampleMu.Lock()
	processes := w.processSnapshot()
	w.sampleMu.Unlock()
	w.recordMu.Lock()
	if n := len(w.steps); cluster != nil && n > 0 {
		cluster["streams"] = listedStreams(w.steps[n-1].Servers)
	}
	sections := LoadSections{
		Cluster: workloadRaw(cluster), Programs: workloadRaw(w.programs),
		ProgramsNotRun: workloadRaw([]any{map[string]any{"program": programDispatch, "mode": redeliverWebhooksMode, "reason": redeliverWebhooksWhy}}),
		Routes:         workloadRaw(w.routes), NotRun: workloadRaw(w.notRun),
		Phases: workloadRaw(w.phases), Steps: workloadRaw(w.steps), Recipients: workloadRaw(w.ledger.changes()),
		ConsumerReads: workloadRaw(w.consumerReads), Processes: workloadRaw(processes), StoredRows: workloadRaw(w.storedRows),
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
	Run       RunFile
	JetStream jetstream.JetStream
	Conn      *nats.Conn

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

type sessionIdentityReservation struct {
	source       string
	count, taken int
}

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

func sessionIdentityID(prefix string, n int) string {
	return fmt.Sprintf("%s-%08d", prefix, n)
}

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

type sessionIdentityPool struct {
	mu       sync.Mutex
	prefixes map[string]sessionIdentityReservation
}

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

func (w *loadWorkload) storeServerLogs(ctx context.Context, _ []ProcessOutput, execution *ExecutionRecord) []FailureRecord {
	var failures []FailureRecord
	for _, server := range w.opts.Servers {
		if server.LogFile == "" {
			continue
		}
		if _, err := os.Stat(server.LogFile); errors.Is(err, os.ErrNotExist) {
			continue
		}
		artifacts, missing, found := w.oc.Recorder.storeArtifacts(ctx, filepath.Dir(server.LogFile), []string{filepath.Base(server.LogFile)})
		execution.Artifacts = append(execution.Artifacts, artifacts...)
		execution.MissingArtifacts = append(execution.MissingArtifacts, missing...)
		failures = append(failures, found...)
		for _, name := range missing {
			failures = append(failures, FailureRecord{Kind: "missing_artifact", Detail: name})
		}
	}
	return failures
}

func (w *loadWorkload) shutdownEvidence(ctx context.Context, outputs []ProcessOutput, execution *ExecutionRecord, load *LoadSections) []FailureRecord {
	var failures []FailureRecord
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
	if load != nil {
		w.recordMu.Lock()
		load.Programs = workloadRaw(w.programs)
		w.recordMu.Unlock()
	}
	return failures
}

func (w *loadWorkload) stopObservers(ctx context.Context) (err error) {
	w.shutdownOnce.Do(func() {
		w.shutdownHooks, err = w.runDriverHooks(ctx, MomentProgramsStopped, "")
		w.closeObserver()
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
// stop return, before run_end_stop; a run that ends before then records its cut when its work ends.
// What it does after the cut, the stop of the listeners and its last event parts among it, has the
// deadline of the attempt's end (ObserverContext.FinalizationBound). The run is cut short where its
// work reached the deadline reserve while ctx lives, and stalled, its work ended, where it wrote no
// event part for its progress bound (watchProgress).
func (w *loadWorkload) Run(ctx context.Context, rec *AttemptRecorder) (out LoadOutcome, runErr error) {
	if rec != w.oc.Recorder {
		return out, errors.New("load workload: a workload belongs to its original recorder")
	}
	out.ShutdownEvidence = w.shutdownEvidence
	reserve := rec.DeadlineAt.Add(-DeadlineReserve)
	deadline, cancel := w.withDeadline(ctx, reserve)
	defer cancel()
	workCtx, stall := context.WithCancelCause(workContext{deadline})
	w.lastPart.Store(time.Now().UnixNano())
	var watch sync.WaitGroup
	watch.Go(func() { w.watchProgress(workCtx, w.opts.ProgressBound, stall) })
	cut := func() time.Time {
		if out.WorkloadCutAt.IsZero() {
			out.WorkloadCutAt = time.Now().UTC()
			w.cutAt(out.WorkloadCutAt)
		}
		return *w.endsAt.Load()
	}
	ending := func(bound time.Duration) (context.Context, context.CancelFunc) {
		deadline := cut()
		if limit := time.Now().Add(bound); limit.Before(deadline) {
			deadline = limit
		}
		return context.WithDeadline(context.WithoutCancel(ctx), deadline)
	}
	var cluster map[string]any
	defer func() {
		stall(nil)
		watch.Wait()
		if stuck := (noProgress{}); errors.As(context.Cause(workCtx), &stuck) {
			out.Stalled, runErr = true, stuck
		}
		cut()
		ended := time.Now().UTC()
		runErr = errors.Join(runErr, w.writeLastRows(ctx))
		out.Sections = w.sections(cluster)
		if !ended.Before(reserve) && ctx.Err() == nil {
			out.CutShort = true
			if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) {
				runErr = nil
			}
			w.recordMu.Lock()
			if w.unclockedStep != "" {
				out.Failures = append(out.Failures, FailureRecord{Kind: "cut_during_starts", Detail: "the deadline reserve cut " + w.unclockedStep, At: new(ended)})
			}
			w.recordMu.Unlock()
		}
		runErr = errors.Join(runErr, w.driver().end())
		_, _, answerErr := w.writeAnswers(ctx, nil)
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
	if err := w.prepareEvaluator(workCtx); err != nil {
		return out, err
	}
	defer func() {
		stopCtx, cancelStop := ending(evaluatorStopBound)
		defer cancelStop()
		runErr = errors.Join(runErr, w.evaluator.stop(stopCtx))
	}()
	cluster, err = w.prepareCluster(workCtx)
	if err != nil {
		return out, err
	}
	broker, _, err := w.startBroker()
	if err != nil {
		return out, err
	}
	defer broker.Close()
	stopIssuer, err := w.startDispatchIdentity()
	if err != nil {
		return out, err
	}
	defer stopIssuer()
	if w.oc.Run.Dispatch {
		if err := w.startPostgres(workCtx); err != nil {
			return out, err
		}
	}
	if w.oc.Run.Run.Audit != nil {
		err := w.startAudit(workCtx)
		defer w.audit.close()
		if err != nil {
			return out, err
		}
		w.audit.engine.StreamConsumerStarts()
	}
	if err := w.tracker.ObserveStream(workCtx, w.js, bus.Stream); err != nil {
		return out, err
	}
	if err := w.moment(workCtx, MomentServersServe, ""); err != nil {
		return out, err
	}
	for _, program := range w.oc.Run.Run.Programs {
		if program.Program == programProbe || (program.Program == programDispatch && !w.oc.Run.Dispatch) {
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
	if err := w.runSetupHooks(workCtx); err != nil {
		return out, err
	}
	if err := w.probeRoutes(workCtx); err != nil {
		return out, err
	}
	if w.probeControl != nil {
		if _, err := w.probeControl.StartNext(workCtx); err != nil {
			return out, err
		}
	}
	if err := w.moment(workCtx, MomentFirstGenerationsReady, ""); err != nil {
		return out, err
	}
	if err := w.startEvaluator(workCtx); err != nil {
		return out, err
	}
	if w.oc.Run.Dispatch {
		if err := w.seedDispatch(workCtx); err != nil {
			return out, err
		}
	}
	if err := w.recordConnectionNames(workCtx); err != nil {
		return out, err
	}
	if err := w.sampleProcesses(workCtx); err != nil {
		return out, err
	}
	defer w.abandonSessions()
	for phaseIndex, phase := range w.oc.Run.Phases {
		if err := w.moment(workCtx, MomentPhaseStart, phase.Name); err != nil {
			return out, err
		}
		for stepIndex, profile := range phase.Profiles {
			duration := phase.Duration
			if phase.StepDuration > 0 {
				duration = phase.StepDuration
			}
			var schedule Schedule
			if w.opts.Schedule == nil {
				schedule, err = buildRampedSchedule(profile, w.oc.Run.Run.Seed, phase.Ramp, duration)
			} else {
				schedule, err = w.opts.Schedule(profile, w.oc.Run.Run.Seed, phase.Ramp+duration)
			}
			if err != nil {
				return out, err
			}
			out.LoadOffered = true
			last := phaseIndex == len(w.oc.Run.Phases)-1 && stepIndex == len(phase.Profiles)-1
			if err := w.runStep(workCtx, phase, stepIndex, profile, schedule, last); err != nil {
				return out, err
			}
		}
	}
	w.publishSettle()
	if err := w.moment(workCtx, MomentProducersStopped, ""); err != nil {
		return out, err
	}
	if err := w.sampleProcesses(workCtx); err != nil {
		return out, err
	}
	if err := w.moment(workCtx, MomentBeforeEndStop, ""); err != nil {
		return out, err
	}
	endCtx, cancelEnd := context.WithDeadline(workCtx, cut())
	defer cancelEnd()
	w.abandonSessions()
	evaluatorErr := w.evaluator.stop(endCtx)
	if w.audit != nil {
		return out, errors.Join(evaluatorErr, w.finishAudit(endCtx))
	}
	return out, errors.Join(evaluatorErr, w.recordConnectionNames(endCtx), w.runEndStop(endCtx))
}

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

func (w *loadWorkload) currentSessions() *workloadSessions {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	return w.sessions
}

func (w *loadWorkload) recordedSessions() *workloadSessions {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	if w.sessions != nil {
		return w.sessions
	}
	return w.abandoned
}

const workloadSessionConcurrency = 4

const maxDropConcurrency = 64

func dropConcurrency(knobs map[string]any) (int, error) {
	value, ok := knobs["drop_concurrency"]
	if !ok {
		return workloadSessionConcurrency, nil
	}
	n, err := knobCount(value)
	if err != nil || n < 1 || n > maxDropConcurrency {
		return 0, fmt.Errorf("%v is not an integer from 1 to %d", value, maxDropConcurrency)
	}
	return n, nil
}

type workloadSessions struct {
	*ListenerSessions
	work              *loadWorkload
	mu                sync.Mutex
	plugins           []sessionPlugin
	specs             map[string]SessionSpec
	roles             map[string]string
	registrations     int
	step              stepSessions
	stepName          string
	stepPlanned       int
	preparing         bool
	dropStops         []StopTranscript
	profileReleaseErr error
}

type stepSessions struct {
	Carried        int        `json:"carried"`
	Started        int        `json:"started"`
	Dropped        int        `json:"dropped"`
	DropsStartedAt *time.Time `json:"drops_started_at"`
	DropsEndedAt   *time.Time `json:"drops_ended_at"`
}

func (s *workloadSessions) startProgress() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("%s before its clock: %d of its %d sessions had started and %d were carried", s.stepName, s.step.Started, s.stepPlanned, s.step.Carried)
}

func keepAliveInterval(interval time.Duration) time.Duration {
	if keep := interval * 3 / 2; keep <= keepAliveBound {
		return keep
	}
	return DefaultRegistrationInterval
}

func sessionKeepAlive(spec SessionSpec) time.Duration {
	return cmp.Or(keepAliveInterval(spec.RegistrationInterval), DefaultRegistrationInterval)
}

const keepAliveBound = contracts.SessionLiveWindow - DefaultRegistrationInterval

// StartSession starts spec's session, on the listener its number places it on, as the plugin
// knobs.session_plugins offers at that number, with the keep-alive interval of its schedule's
// interval. A session that runs from an earlier step is not started again but reconciled with spec
// (carrySession).
func (s *workloadSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if digits, ok := strings.CutPrefix(spec.ID, harnessdrop.SessionPrefix); ok {
		number, err := strconv.Atoi(digits)
		if err != nil {
			return err
		}
		if len(s.plugins) != 0 {
			plugin := s.plugins[number%len(s.plugins)]
			spec.Plugin, spec.PluginVersion = plugin.Plugin, plugin.PluginVersion
		}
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
	s.mu.Lock()
	current, carried := s.specs[spec.ID]
	s.mu.Unlock()
	if carried {
		return s.carrySession(ctx, current, spec)
	}
	start := spec
	start.RegistrationInterval = keepAliveInterval(spec.RegistrationInterval)
	if err := retryRefused(ctx, func() error { return s.ListenerSessions.StartSession(ctx, start) }); err != nil {
		return err
	}
	s.mu.Lock()
	s.specs[spec.ID] = spec
	s.work.ledger.reads(spec.ID, !spec.Policy.Absent && !spec.Revoked, time.Now().UTC())
	if s.preparing {
		s.step.Started++
		s.work.progress.started()
	}
	s.mu.Unlock()
	s.work.tracker.RecordSessionStart(time.Now().UTC())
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
		if err := s.ListenerSessions.BindRole(ctx, spec.ID, role); err != nil {
			return err
		}
	}
	return nil
}

func (s *workloadSessions) carrySession(ctx context.Context, current, spec SessionSpec) error {
	if spec.Listener != current.Listener {
		if err := s.MoveSession(ctx, spec.ID, spec.Listener); err != nil {
			return err
		}
	}
	if spec.Policy != current.Policy {
		if err := s.SetAnswerPolicy(spec.ID, spec.Policy); err != nil {
			return err
		}
	}
	if spec.RegistrationInterval != current.RegistrationInterval {
		if err := s.SetRegistrationInterval(spec.ID, sessionKeepAlive(spec)); err != nil {
			return err
		}
	}
	if !current.Revoked && !slices.Equal(current.Topics, spec.Topics) {
		if err := s.FollowTopics(ctx, spec.ID, spec.Topics); err != nil {
			return err
		}
	} else {
		spec.Topics = current.Topics
	}
	spec.Revoked = current.Revoked
	s.mu.Lock()
	s.specs[spec.ID] = spec
	s.step.Carried++
	if s.preparing {
		s.work.progress.started()
	}
	s.mu.Unlock()
	return nil
}

// StopSession stops a session. The session has ended whatever the listener answered, so a call
// that fails leaves no record of it as running.
func (s *workloadSessions) StopSession(ctx context.Context, id string) error {
	if _, err := s.running(id); err != nil {
		return err
	}
	stopErr := s.ListenerSessions.StopSession(ctx, id)
	s.mu.Lock()
	delete(s.specs, id)
	if s.preparing {
		s.work.progress.stopped()
	}
	s.mu.Unlock()
	s.work.tracker.RecordSessionEnd(time.Now().UTC())
	return stopErr
}

func (s *workloadSessions) dropSession(ctx context.Context, id string) error {
	err := retryRefused(ctx, func() error { return s.ListenerSessions.UnfollowTopics(ctx, id) })
	if err == nil {
		s.mu.Lock()
		spec := s.specs[id]
		spec.Topics = nil
		s.specs[id] = spec
		s.mu.Unlock()
	}
	return errors.Join(err, s.StopSession(ctx, id))
}

func (s *workloadSessions) beginStep(ctx context.Context, step string, schedule Schedule) error {
	concurrency, err := dropConcurrency(s.work.oc.Run.Run.Knobs)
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
	s.stepName, s.stepPlanned = step, len(schedule.Sessions)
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
				errs[i] = s.dropSession(ctx, dropped[i])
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

func retryRefused(ctx context.Context, fn func() error) error {
	if ctx.Value(loadOutcomeKey{}) != nil {
		return fn()
	}
	var err error
	for attempt := range 6 {
		err = fn()
		if err == nil || !systemRefused(LoadError{Status: loadErrorStatus(err)}) {
			break
		}
		if workloadSleep(ctx, time.Duration(attempt+1)*300*time.Millisecond) != nil {
			return err
		}
	}
	return err
}

func (s *workloadSessions) FollowTopics(ctx context.Context, id string, topics []string) error {
	if err := retryRefused(ctx, func() error { return s.ListenerSessions.FollowTopics(ctx, id, topics) }); err != nil {
		return err
	}
	s.mu.Lock()
	spec := s.specs[id]
	spec.Topics = slices.Clone(topics)
	s.specs[id] = spec
	s.mu.Unlock()
	return nil
}

func (s *workloadSessions) MoveSession(ctx context.Context, id, listener string) error {
	err := s.ListenerSessions.MoveSession(ctx, id, listener)
	var refusal *RefusedRegistration
	if err != nil && !errors.As(err, &refusal) {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.specs[id]
	spec.Listener = listener
	s.specs[id] = spec
	return err
}

func (s *workloadSessions) SetAnswerPolicy(id string, policy AnswerPolicy) error {
	at := time.Now().UTC()
	if err := s.ListenerSessions.SetAnswerPolicy(id, policy); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.specs[id]
	if !policy.Absent {
		at = time.Now().UTC()
	}
	s.work.ledger.reads(id, !policy.Absent && !spec.Revoked, at)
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

func (s *workloadSessions) roleHolder(role string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roles[role]
}

func (s *workloadSessions) spec(id string) (SessionSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, ok := s.specs[id]
	return spec, ok
}

func (s *workloadSessions) revoked(id string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if spec, ok := s.specs[id]; ok {
		s.work.ledger.reads(id, false, at)
		spec.Revoked = true
		s.specs[id] = spec
	}
}

func (w *loadWorkload) liveReplicas() []ReplicaProcess {
	w.programMu.RLock()
	defer w.programMu.RUnlock()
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

func (r workloadReplicas) SampleProcesses(ctx context.Context) error {
	return r.work.sampleProcesses(ctx)
}

func (r workloadReplicas) SIGKILL(_ context.Context, replica ReplicaProcess) error {
	return r.work.children[replica.InstanceID].Signal(syscall.SIGKILL)
}

func (r workloadReplicas) SIGTERM(_ context.Context, replica ReplicaProcess) error {
	return r.work.children[replica.InstanceID].Signal(syscall.SIGTERM)
}

func (r workloadReplicas) Wait(ctx context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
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
		err = &listenerclient.Refusal{URL: method + " " + req.URL.Path, Status: response.StatusCode, Body: raw}
	}
	return raw, response.StatusCode, err
}

func (w *loadWorkload) questionMap(ctx context.Context) error {
	if w.questionURL == "" {
		if w.beforeCounters[programDispatch] {
			return errRouteNotServed
		}
		return errors.New("load workload: no served question-map route")
	}
	w.tracker.RecordQuestionMap(time.Now().UTC())
	_, _, err := w.call(ctx, http.MethodGet, w.questionURL, nil)
	return err
}

func (w *loadWorkload) seedDispatch(ctx context.Context) error {
	if w.dispatchURL == "" {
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
	if w.questionURL != "" {
		w.questionURL += "?kind=artifact&id=" + url.QueryEscape(issue.PrimaryArtifactID)
	}
	return w.emit(ctx, "dispatch_seed", map[string]string{"project": workloadProject, "artifact_id": issue.PrimaryArtifactID})
}

func (w *loadWorkload) dispatchBase() (string, error) {
	if w.dispatchURL == "" {
		return "", errors.New("load workload: the run has started no Dispatch")
	}
	return w.dispatchURL, nil
}

func (w *loadWorkload) webhook(ctx context.Context, client *listenerclient.Client, hook ProfileWebhook) error {
	if hook.Route == "slack" || hook.recipe.retryOf != 0 {
		return w.profileSlackWebhook(ctx, client, hook)
	}
	at := time.Now().UTC()
	id, seq := uuid.NewString(), w.readID.Add(1)
	raw, err := webhookPayload(hook, id, seq, at)
	if err != nil {
		return err
	}
	w.tracker.RecordWebhookDelivery(at, hook.Route, hook.Event)
	_, _, err = w.postWebhook(ctx, client, hook, id, raw, at, 0)
	return err
}

func (w *loadWorkload) postWebhook(ctx context.Context, client *listenerclient.Client, hook ProfileWebhook, id string, raw []byte, at time.Time, retry int) (int, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.URL+"/webhook/"+hook.Route, bytes.NewReader(raw))
	if err != nil {
		return 0, time.Now().UTC(), err
	}
	req.Header = w.webhookHeader(hook, id, raw, at)
	if retry > 0 {
		req.Header.Set("X-Slack-Retry-Num", strconv.Itoa(retry))
		req.Header.Set("X-Slack-Retry-Reason", "http_timeout")
	}
	response, err := w.opts.HTTP.Do(req)
	if err != nil {
		return 0, time.Now().UTC(), err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	answered := time.Now().UTC()
	if err != nil {
		return response.StatusCode, answered, err
	}
	if response.StatusCode/100 != 2 {
		return response.StatusCode, answered, &listenerclient.Refusal{URL: req.URL.String(), Status: response.StatusCode, Body: body}
	}
	return response.StatusCode, answered, nil
}

func webhookPayload(hook ProfileWebhook, id string, seq uint64, at time.Time) ([]byte, error) {
	if hook.recipe != nil {
		return profileWebhookPayload(hook, id, at)
	}
	payload := map[string]any{
		"action": "completed", "ref": "refs/heads/main", "after": strings.Repeat("a", 40),
		"repository":   map[string]any{"name": "load", "full_name": "example/load", "owner": map[string]string{"login": "example"}},
		"sender":       map[string]string{"login": "load-person", "type": "User"},
		"pull_request": map[string]any{"number": 1, "title": "Load workload", "html_url": "https://example.invalid/pull/1"},
		"number":       1, "comment": map[string]any{"id": seq, "body": "Load workload", "html_url": "https://example.invalid/comment/1"},
		"workflow_run": map[string]any{"id": seq, "name": "load", "status": "completed", "conclusion": "success", "head_branch": "main", "head_sha": strings.Repeat("a", 40)},
		"check_run":    map[string]any{"id": seq, "name": "load", "status": "completed", "conclusion": "success", "head_sha": strings.Repeat("a", 40)},
	}
	return json.Marshal(payload)
}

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

const replayLinesPerPart = 1000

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

type workloadReplayCorpus struct {
	Name                     string `json:"name"`
	Source                   string `json:"source"`
	ManifestObject           string `json:"manifest_object"`
	ManifestSHA256           string `json:"manifest_sha256"`
	ManifestObjectGeneration string `json:"manifest_object_generation"`
	Deliveries               int    `json:"deliveries"`
	FilesVerified            bool   `json:"files_verified"`
}

func (w *loadWorkload) replayRate(name string) float64 {
	for _, phase := range w.oc.Run.Run.Phases {
		if phase.Name == name && phase.ReplayRatePerS != nil {
			return *phase.ReplayRatePerS
		}
	}
	return 0
}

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
	raw, object, err := client.GetBytesUpTo(ctx, bucket, prefix+"manifest.json", 0, maxCorpusManifestBytes)
	if err != nil {
		return fmt.Errorf("load workload: corpus: %w", err)
	}
	if sum := sha256Hex(raw); sum != corpus.ManifestSHA256 {
		return fmt.Errorf("load workload: the staged %smanifest.json has SHA-256 %s, and the run names %s", prefix, sum, corpus.ManifestSHA256)
	}
	files, err := corpusManifestFiles(raw)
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
	for _, file := range files {
		if err := checkCorpusPath(file.path); err != nil {
			return fmt.Errorf("load workload: %w", err)
		}
		data, _, err := client.GetBytesUpTo(ctx, bucket, prefix+file.path, 0, file.maxBytes)
		if err != nil {
			return fmt.Errorf("load workload: corpus: %w", err)
		}
		local := filepath.FromSlash(file.path)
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
		cfg.ForeignSecret, cfg.ForeignSecretCount = rand.Text(), foreign
	}
	return cfg, nil
}

func (w *loadWorkload) recordReplay(ctx context.Context, result ReplayResult, window *answerWindow) error {
	r := w.replay
	r.Sent = result.Sent
	r.ForeignSecret.Sent, r.ForeignSecret.Refused = result.ForeignSecretSent, result.ForeignSecret401Count
	if result.AchievedRatePerSec > 0 {
		r.OfferedPerS = new(result.AchievedRatePerSec)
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
		observed := workloadAnswer{RequestID: w.answerID.Add(1), ScheduledAt: new(delivery.ScheduledAt.UTC()), StartedAt: at,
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
		if ms, ok := window.sinceScheduled(observed); ok {
			w.replayScheduledSamples = append(w.replayScheduledSamples, ms)
		}
		w.tracker.RecordWebhookDelivery(at, strings.TrimPrefix(delivery.Route, "/webhook/"), delivery.Event)
		value := struct {
			workloadAnswer
			Index         int    `json:"index"`
			Event         string `json:"event"`
			HTTPStatus    *int   `json:"status"`
			Outcome       string `json:"outcome"`
			ForeignSecret bool   `json:"foreign_secret"`
			Err           string `json:"error,omitempty"`
		}{observed, i, delivery.Event, status, outcome, delivery.ForeignSecret, delivery.Err}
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

type kvSequence struct {
	last    uint64
	created time.Time
}

func kvWriteRates(known []string, before, after map[string]kvSequence, started time.Time, elapsed time.Duration) (map[string]float64, error) {
	owed := slices.AppendSeq(slices.AppendSeq(slices.Clone(known), maps.Keys(before)), maps.Keys(after))
	slices.Sort(owed)
	rates := map[string]float64{}
	var errs []error
	for _, bucket := range slices.Compact(owed) {
		first, inFirst := before[bucket]
		last, inLast := after[bucket]
		inFirst = inFirst || inLast && last.created.After(started)
		missing := ""
		switch {
		case !inFirst && !inLast:
			missing = "first and last"
		case !inFirst:
			missing = "first"
		case !inLast:
			missing = "last"
		}
		if missing != "" {
			errs = append(errs, fmt.Errorf("load workload: key-value bucket %s is missing from the step's %s read", bucket, missing))
			continue
		}
		rate, err := KVWriteRate(first.last, last.last, elapsed)
		if err != nil {
			errs = append(errs, fmt.Errorf("load workload: key-value bucket %s: %w", bucket, err))
			continue
		}
		rates[bucket] = rate
	}
	return rates, errors.Join(errs...)
}

func (w *loadWorkload) kvSequences(ctx context.Context) (map[string]kvSequence, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := map[string]kvSequence{}
	streams := w.js.ListStreams(ctx)
	for info := range streams.Info() {
		if bucket, ok := strings.CutPrefix(info.Config.Name, authKVStream); ok {
			result[bucket] = kvSequence{last: info.State.LastSeq, created: info.Created}
		}
	}
	if err := streams.Err(); err != nil {
		return result, fmt.Errorf("load workload: list the key-value buckets: %w", err)
	}
	return result, nil
}

func (w *loadWorkload) lastStored(ctx context.Context, bound time.Duration) (uint64, error) {
	for deadline := time.Now().Add(bound); ; {
		tryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(tryCtx))
		cancel()
		if err == nil {
			return info.State.LastSeq, nil
		}
		if ctx.Err() != nil || w.conn.IsClosed() || !time.Now().Before(deadline) || !systemRefused(LoadError{Status: loadErrorStatus(err)}) {
			return 0, namedRequest("read stream "+bus.Stream, err)
		}
		if err := workloadSleep(ctx, time.Second); err != nil {
			return 0, err
		}
	}
}

func (w *loadWorkload) keepEventRecords(ctx context.Context, records []EventRecord, frames []FrameTranscript, ended time.Time, step int) error {
	eventCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var err error
	for i := range records {
		completeKillTimings(&records[i], frames, ended)
		completeRevocations(&records[i], frames, w.tracker.path)
		if complete := records[i].complete; complete != nil {
			err = errors.Join(err, complete(eventCtx, &records[i], frames))
		}
		err = errors.Join(err, completeOwnMessages(&records[i], frames), w.writeEventRecord(eventCtx, &records[i], step))
	}
	byKind := RegisteredEventMakers()
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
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
	return err
}

func withoutProfileWebhooks(schedule Schedule) Schedule {
	resolved := *schedule.resolved
	messages := make([]ProfileMessage, 0, len(schedule.Messages))
	publications := make([]resolvedPublication, 0, len(resolved.messages))
	moved := make([]int, len(resolved.messages))
	for i, publication := range resolved.messages {
		if publication.cause.kind == causeWebhook {
			continue
		}
		moved[i] = len(messages)
		messages = append(messages, schedule.Messages[i])
		publications = append(publications, publication)
	}
	for i := range publications {
		if cause := &publications[i].cause; cause.kind == causeMessage {
			cause.index = moved[cause.index]
		}
	}
	resolved.messages = publications
	schedule.Messages, schedule.Webhooks, schedule.resolved = messages, nil, &resolved
	return schedule
}

func (w *loadWorkload) runStep(ctx context.Context, phase EffectivePhase, index int, profile ResolvedProfile, schedule Schedule, last bool) (stepErr error) {
	if err := schedule.validatePhysical(); err != nil {
		return err
	}
	if sessions := w.currentSessions(); sessions != nil {
		sessions.mu.Lock()
		releaseErr := sessions.profileReleaseErr
		sessions.mu.Unlock()
		if releaseErr != nil {
			return fmt.Errorf("load workload: unresolved causal profile role release: %w", releaseErr)
		}
	}
	defer func() {
		w.profileWebhooks.mu.Lock()
		clear(w.profileWebhooks.originals)
		w.profileWebhooks.mu.Unlock()
	}()
	w.publishAcks, w.fetchTimes = w.publishAcks[:0], w.fetchTimes[:0]
	scope := answerScope{phase: phase.Name, step: index}
	ctx = context.WithValue(ctx, answerScopeKey{}, scope)
	w.progress.begin(phase.Name, index, len(schedule.Sessions))
	defer w.reportProgress(ctx, w.opts.ProgressBound/progressReports)()
	if w.labels != nil {
		w.labels.begin(w.runningListeners())
	}
	replayRate, profiled := w.replayRate(phase.Name), schedule
	if replayRate > 0 {
		schedule = withoutProfileWebhooks(schedule)
	}
	if w.sessions == nil {
		plugins, err := sessionPlugins(w.oc.Run.Run.Knobs[sessionPluginsKnob])
		if err != nil {
			return fmt.Errorf("load workload: knobs.%s: %w", sessionPluginsKnob, err)
		}
		listeners := map[string]*listenerclient.Client{}
		for _, replica := range w.liveReplicas() {
			listeners[replica.InstanceID] = w.clients[replica.InstanceID]
		}
		driver, err := NewListenerSessions(ListenerSessionsConfig{
			Connect: w.connectSession, Listeners: listeners, Seed: schedule.Seed, RecordArrivals: w.driver().observed(), observed: w.driver().observed(),
			recipients: w.ledger,
		})
		if err != nil {
			return err
		}
		w.recordMu.Lock()
		w.sessions = &workloadSessions{ListenerSessions: driver, work: w, plugins: plugins, specs: map[string]SessionSpec{}, roles: map[string]string{}}
		w.recordMu.Unlock()
	}
	sessions := w.sessions
	eventContext := &EventContext{Sessions: sessions, Replicas: w.liveReplicas(), SettleBound: w.oc.Run.Settle,
		ObserverServer: w.oc.Run.Run.ObserverServer, ReplicaController: workloadReplicas{work: w, sessions: sessions},
		NATSController: w.opts.NATSController, BracketHooks: slices.Clone(w.opts.EventBracketHooks)}
	if w.probeControl != nil {
		eventContext.Probe = w.probeControl
	}
	w.lastEvent = eventContext
	if eventContext.NATSController == nil {
		eventContext.NATSController = workloadNodes{w}
	}
	eventContext.Faults = w.faultContext(sessions, eventContext)
	if w.audit != nil && w.oc.Run.Run.Audit.NoJS {
		eventContext.SendNoJSRequests = func(ctx context.Context, share float64) (NoJSRequests, error) {
			return w.sendNoJSRequests(ctx, share, schedule.Duration-eventContext.load.event.At)
		}
	}
	eventContext.RevokeCredential = func(ctx context.Context, id string) ([]EventEvidence, error) {
		at := time.Now().UTC()
		w.broker.Revoke(id)
		next, err := RevokeUser(w.auth, "session-"+id)
		if err != nil {
			return nil, err
		}
		if err := w.applyAuth(ctx, eventContext, next); err != nil {
			return nil, err
		}
		sessions.revoked(id, at)
		return []EventEvidence{{Kind: "credential_revoked", At: time.Now().UTC(), Detail: id}}, nil
	}
	eventContext.slowInterval, eventContext.leaderSettle, eventContext.revokedWatch = w.opts.SlowInterval, w.opts.LeaderSettle, w.opts.RevokedWatch
	eventContext.Admits = func(_ context.Context, id string) ([]string, error) { return w.admits(id) }
	eventContext.OpenPaths = func(ctx context.Context, id string) (SessionPaths, error) { return w.openPaths(ctx, sessions, id) }
	var firstSeq uint64
	sendMarked := func(ctx context.Context, via, id, marker string, until time.Time) error {
		for {
			began, ctx := time.Now(), recordingCalls(ctx)
			err := w.clients[via].Send(ctx, listenerwire.SendRequest{
				MessageBody: listenerwire.MessageBody{Source: "agent", Message: marker}, TargetSession: id,
			})
			if err == nil {
				return nil
			}
			if !eventContext.refused(ctx, actionMessage, id, began, err) || !time.Now().Before(until) {
				return err
			}
			if err := workloadSleep(ctx, moveRetryPause); err != nil {
				return err
			}
		}
	}
	eventContext.StoreMessages = func(ctx context.Context, via, ids []string, count int) ([]MovedMessage, error) {
		result := make([]MovedMessage, 0, count)
		until := time.Now().Add(eventContext.bound())
		for i := range count {
			id := ids[i%len(ids)]
			fence, err := w.drainStream(ctx)
			if err != nil {
				return result, err
			}
			marker := w.eventMarker(eventContext.load.event.Name)
			if err := sendMarked(ctx, via[i%len(via)], id, marker, until); err != nil {
				return result, err
			}
			stored, err := w.markedStored(ctx, fence, marker, func(subject string) bool { return onAgentSubject(subject, id) })
			if err != nil {
				return result, err
			}
			if len(stored) == 0 {
				return result, errors.New("load workload: an event's send has no independently observed stored copy")
			}
			result = append(result, MovedMessage{SessionID: id, Stored: stored[0]})
		}
		return result, nil
	}
	eventContext.StoreForEach = func(ctx context.Context, via, ids []string, then func(context.Context, int) error) ([]MovedMessage, error) {
		fence, marker, until := w.tracker.LastObservedSeq(), w.eventMarker(eventContext.load.event.Name), time.Now().Add(eventContext.bound())
		send := func(ctx context.Context, i int) error {
			return sendMarked(ctx, via[i%len(via)], ids[i], marker+" for "+ids[i], until)
		}
		var sent error
		if then == nil {
			sent = runBounded(ctx, len(ids), storeConcurrency, func(i int) error { return send(ctx, i) })
		} else {
			sent = atOnce(ctx, len(ids), func(ctx context.Context, i int) error {
				if err := send(ctx, i); err != nil {
					return err
				}
				return then(ctx, i)
			})
		}
		copies := make(map[string]StoredMessage, len(ids))
		stored, err := w.markedStored(ctx, fence, marker, func(subject string) bool {
			session, direct := agentSubjectSession(subject)
			return direct && slices.Contains(ids, session)
		})
		for _, message := range stored {
			session, _ := agentSubjectSession(message.Subject)
			if _, again := copies[session]; !again {
				copies[session] = message
			}
		}
		result := make([]MovedMessage, 0, len(ids))
		for _, id := range ids {
			if message, found := copies[id]; found {
				result = append(result, MovedMessage{SessionID: id, Stored: message})
			}
		}
		if err := errors.Join(sent, err); err != nil {
			return result, err
		}
		if len(result) < len(ids) {
			return result, fmt.Errorf("load workload: %d of an event's %d sends have no independently observed stored copy", len(ids)-len(result), len(ids))
		}
		return result, nil
	}
	if err := sessions.beginStep(ctx, fmt.Sprintf("phase %s step %d", phase.Name, index), schedule); err != nil {
		return err
	}
	profileRun, profileErr := w.prepareProfileRuntime(ctx, schedule)
	if profileErr != nil {
		return profileErr
	}
	defer func() {
		cleanup := ctx
		if last || stepErr != nil {
			var cancel context.CancelFunc
			cleanup, cancel = context.WithTimeout(context.WithoutCancel(ctx), w.opts.ReadyTimeout)
			defer cancel()
		}
		if !last || stepErr != nil {
			releaseErr := profileRun.releaseRoles(cleanup, sessions, schedule.physicalRoles(), "transition-role-release")
			sessions.mu.Lock()
			sessions.profileReleaseErr = errors.Join(sessions.profileReleaseErr, releaseErr)
			sessions.mu.Unlock()
			stepErr = errors.Join(stepErr, releaseErr)
			return
		}
		stepErr = errors.Join(stepErr, profileRun.cleanupRoles(cleanup, sessions, schedule.resolved.profile.keeps))
	}()
	prepared := time.Now().UTC()
	started, rampEnd, ended := prepared, prepared.Add(phase.Ramp), time.Time{}
	scheduleStarted := make(chan struct{})
	firstSeq = w.tracker.LastObservedSeq()
	unreadableBefore := w.tracker.UnreadableMessages()
	var beforeKV, afterKV map[string]kvSequence
	var beforeKVAt time.Time
	var beforeKVErr, afterKVErr error
	var tcpCounters *PhaseTCPCounters
	var err error
	var records []EventRecord
	var kept ScheduleKept
	var fault plantedFault
	if phase.Fault != nil && index == 0 {
		if fault, err = startPlantedFault(eventContext, *phase.Fault); err != nil {
			return fmt.Errorf("load workload: %w", err)
		}
		defer func() { stepErr = errors.Join(stepErr, fault.disarm()) }()
	}
	var settled time.Time
	var held heldReads
	sample := func(ctx context.Context, previous time.Time) (time.Time, error) {
		sessions.recordRegistrations()
		start, err := w.sampleConsumers(ctx, previous)
		if err != nil && !isSampleMissed(err) {
			return start, err
		}
		return start, w.sampleProcesses(ctx)
	}
	sampleRows := func(ctx context.Context, previous time.Time) (time.Time, error) {
		return previous, w.sampleHeld(ctx, eventContext, sessions, &held, time.Now().UTC())
	}
	running, endSchedule := context.WithCancel(ctx)
	defer endSchedule()
	stopSampler := make(chan struct{})
	var sampler sync.WaitGroup
	var samplerErr, rowsErr, endRowsErr error
	runSampler := func(failed *error, sample func(context.Context, time.Time) (time.Time, error)) {
		ticker := time.NewTicker(w.opts.SampleInterval)
		defer ticker.Stop()
		var previous time.Time
		for {
			var err error
			if previous, err = sample(running, previous); err != nil {
				*failed = err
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
	eventContext.Sleep = workloadSleep
	defer func() {
		w.progress.to(stageRecording)
		if ended.IsZero() {
			ended = time.Now().UTC()
			if tcpCounters != nil {
				tcpCounters.End = readTCPCounters()
			}
		}
		clocked := false
		select {
		case <-scheduleStarted:
			clocked = true
		default:
		}
		registrations := sessions.recordRegistrations()
		var cut faultCut
		if fault != nil && phase.Fault.Name == "count_at_send" {
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), faultMetricsBound)
			if read := eventContext.Faults.ReadListenerMetrics; read != nil {
				cut.AfterMetrics, cut.AfterMetricsErr = read(readCtx, metricsAfter)
			} else {
				cut.AfterMetricsErr = errors.New("count_at_send: no /metrics read")
			}
			readCancel()
		}
		frames := sessions.Transcripts()
		comparisonCut := time.Now().UTC()
		changes := w.ledger.changes().asOf(wallTime(comparisonCut))
		away := changes.absences()
		counted := countPhase(phaseWindow{rampEnd: rampEnd, ended: ended, settled: settled, cut: comparisonCut, onTheWay: w.oc.Run.Settle},
			w.tracker.StoredAfter(firstSeq), frames, registrations, changes)
		serviceCensus := w.serviceConsumerCensus(counted.stored, rampEnd, ended)
		if clocked && fault != nil && phase.Fault.Name == "drop_after_storage" {
			cut.Stored, cut.Eligible, cut.Forwarded = counted.stored, counted.owed, counted.forwarded
			cut.StreamID, cut.DropEvidenceErr = w.dropStreamID(context.WithoutCancel(ctx))
		}
		if fault != nil {
			if clocked {
				cut.MeasuredFrom, cut.WorkloadStoppedAt = rampEnd, ended
			}
			cut.Frames, cut.Registrations, cut.Counts, cut.Lost, cut.Away, cut.SettledAt, cut.ComparisonCutAt = frames, registrations, counted.summary, counted.lost, away, settled, comparisonCut
			faultCtx, faultCancel := context.WithTimeout(context.WithoutCancel(ctx), faultFinalizeBound)
			stepErr = errors.Join(stepErr, fault.finalize(faultCtx, cut), fault.disarm())
			faultCancel()
			records = append(records, fault.record())
		}
		if !clocked {
			stepErr = errors.Join(stepErr, w.keepEventRecords(ctx, records, frames, ended, index))
			progress := sessions.startProgress()
			w.recordMu.Lock()
			w.unclockedStep = progress
			w.recordMu.Unlock()
			return
		}
		kvRates, kvErr := kvWriteRates(w.knownBuckets(), beforeKV, afterKV, beforeKVAt, ended.Sub(started))
		w.keepKVSequences(phase.Name, index, ended.Sub(started), kvRates, beforeKV, afterKV)
		stepErr = errors.Join(stepErr, beforeKVErr, afterKVErr, kvErr)
		profileAxes := map[string]float64{}
		var profileSteps []float64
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
		var faultName *string
		if fault != nil {
			faultName = &phase.Fault.Name
		}
		var replayRatePerS *float64
		if replayRate > 0 {
			replayRatePerS = &replayRate
		}
		sessions.mu.Lock()
		cameBy, stops := sessions.step, append([]StopTranscript{}, sessions.dropStops...)
		sessions.mu.Unlock()
		stops = append(stops, sessions.Stops()...)
		answers, answerParts, answerErr := w.writeAnswers(ctx, &answerWindow{scope, started, rampEnd, ended})
		eventContext.keepAlivesRefused(&kept, sessions.takeRefusedKeepAlives())
		errorsCtx, errorsCancel := context.WithTimeout(context.WithoutCancel(ctx), answerPartBound)
		stepErr = errors.Join(stepErr, endRowsErr, answerErr, w.emitLoadErrors(errorsCtx, kept.Errors))
		errorsCancel()
		offered := w.tracker.MeasureSteadyWindow(rampEnd, ended)
		sessionsHeld, rolesHeld := held.mean(rampEnd, ended)
		beforeCounters := slices.Contains(slices.Collect(maps.Values(w.beforeCounters)), true)
		load := stepLoad(kept, phase.Ramp, schedule.Duration, map[string]LoadCounts{
			"live_sessions": {Planned: float64(len(schedule.Sessions)), Sent: offered.LiveSessions, Accepted: sessionsHeld},
			"roles_held":    {Planned: float64(len(schedule.Roles)), Sent: offered.RolesHeld, Accepted: rolesHeld},
		}, familyStores(profile.Axes, profiled, phase.Ramp, replayRate > 0, beforeCounters, counted.stored))
		load.ControlWakes = countOf(counted.stored, StoredMessage.controlWake)
		stepErr = errors.Join(stepErr, w.keepEventRecords(ctx, records, frames, ended, index))
		eventNames := []string{}
		for _, record := range records {
			eventNames = append(eventNames, record.Name)
		}
		var settledAt *time.Time
		if !settled.IsZero() {
			settledAt = &settled
		}
		streamReads := w.streamReads.summarize(counted.stored, w.tracker.Stored())
		bytesRead, readsThrough := programStreamBytes(streamReads), w.streamReads.through().UTC()
		phaseRecord := PhaseRecord{
			PhaseMeasures: PhaseMeasures{
				Name: phase.Name, Step: &index,
				Profile: PhaseProfile{Version: profile.Version, Provisional: profile.Provisional, Scale: &profile.Scale,
					Steps: profileSteps, Axes: profileAxes, Seed: schedule.Seed},
				PreparedAt: prepared, StartedAt: started, RampEndAt: rampEnd, EndedAt: ended, SettledAt: settledAt, ComparisonCutAt: comparisonCut,
				ReplayRatePerS: replayRatePerS, Offered: &offered, Load: &load, Counts: &counted.summary,
				LostDeliveries: counted.lost, UndecidedDeliveries: counted.undecided, UnowedReceipts: counted.unowed, RoleForwards: counted.forwarded,
				UnreadableMessages: w.tracker.UnreadableMessages() - unreadableBefore,
				Answers:            &answers, RequestAnswers: &answerParts, KVWritesPerS: kvRates,
				StreamBytesRead: &bytesRead, StreamBytesPerDelivered: StreamBytesPerDeliveredMessage(bytesRead, counted.summary.Delivered),
				StreamReads: streamReads, StreamReadsThroughAt: &readsThrough,
				Events: eventNames, Fault: faultName,
			},
			Sessions: cameBy, Stops: stops, Registrations: registrations, Frames: frames, StoredMessages: counted.followed, UnfollowedStored: counted.others,
			ServiceConsumers: serviceCensus, TCPCounters: tcpCounters,
		}
		if w.labels != nil {
			phaseRecord.OfferedLabels = new(w.labels.take())
		}
		w.recordMu.Lock()
		w.phases = append(w.phases, phaseRecord)
		w.recordMu.Unlock()
	}()
	options := ScheduleRunOptions{Events: eventContext, StartConcurrency: workloadSessionConcurrency, RoleHolder: sessions.roleHolder, Kept: &kept}
	options.ScheduleStarted = func(at time.Time) {
		started, rampEnd = at, at.Add(phase.Ramp)
		w.streamReads.beginWindow(rampEnd)
		profileRun.start(at, phase.Ramp, schedule.Duration)
		sessions.mu.Lock()
		sessions.preparing = false
		sessions.mu.Unlock()
		w.progress.to(stageSchedule)
		close(scheduleStarted)
		sampler.Go(func() { runSampler(&samplerErr, sample) })
		sampler.Go(func() { runSampler(&rowsErr, sampleRows) })
	}
	endSteady := func(at time.Time) {
		after := context.WithoutCancel(ctx)
		ended = at
		afterKV, afterKVErr = w.kvSequences(after)
		tcpCounters.End = readTCPCounters()
		if ended.After(rampEnd) {
			endRowsErr = w.sampleHeld(after, eventContext, sessions, &held, ended.Add(-time.Nanosecond))
		}
	}
	options.ScheduleEnded = endSteady
	options.BeforeClock = func(ctx context.Context) error {
		if fault != nil {
			if err := fault.arm(ctx); err != nil {
				return err
			}
		}
		beforeKVAt = time.Now()
		beforeKV, beforeKVErr = w.kvSequences(ctx)
		tcpCounters = &PhaseTCPCounters{Start: readTCPCounters()}
		return nil
	}
	if fault != nil {
		options.Acts = fault.acts(phase.Ramp)
	}
	firstClient := func() (*listenerclient.Client, error) {
		replicas := eventContext.liveReplicas()
		w.programMu.RLock()
		defer w.programMu.RUnlock()
		for _, replica := range replicas {
			if client := w.clients[replica.InstanceID]; client != nil {
				return client, nil
			}
		}
		return nil, errors.New("load workload: no live listener")
	}
	options.BindRole = func(ctx context.Context, role, id string) error { return w.bindRole(ctx, sessions, role, id) }
	options.profileKeep = func(ctx context.Context, i int) error {
		return profileRun.claimKept(ctx, sessions, schedule.resolved.profile.keeps[i])
	}
	options.profileConnected = func(ctx context.Context, request peakRoleRequest) error {
		return profileRun.roleRequest(ctx, sessions, scheduleSessionID(request.sender), scheduleRoleID(request.role),
			fmt.Sprintf("connected-%d-%d", request.role, request.at), false, true)
	}
	options.Webhook = func(ctx context.Context, hook ProfileWebhook) error {
		client, err := firstClient()
		if err != nil {
			return err
		}
		return w.webhook(ctx, client, hook)
	}
	options.QuestionMap = w.questionMap
	profileReaders, err := w.prepareProfileServices(ctx, schedule)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.opts.ReadyTimeout)
		defer cancel()
		stepErr = errors.Join(stepErr, profileReaders.Close(cleanup))
	}()
	options.Fetch, options.profileReads = profileReaders.Fetch, profileReaders.reads
	options.profileDrain = profileReaders.Drain
	options.publish = func(ctx context.Context, publication resolvedPublication) error {
		switch publication.path {
		case publicationState:
			return profileRun.publishState(ctx, publication)
		case publicationRate:
			return profileRun.publishRate(ctx, publication)
		case publicationTopic, publicationDispatch:
			return profileRun.publishEnvelope(ctx, publication)
		case publicationKeep, publicationRefused:
			return profileRun.roleRequest(ctx, sessions, publication.sender, publication.target, publication.identity,
				publication.path == publicationKeep, false)
		default:
			return errors.New("physical schedule: unknown publication path")
		}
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
			hooks = w.driveHooks(eventContext, sessions)
		}
		scheduleCtx = WithDriveHooks(running, hooks)
	}
	if _, err := sample(ctx, time.Time{}); err != nil {
		return err
	}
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
	producersStopped := time.Now().UTC()
	w.progress.to(stageSettling)
	if ended.IsZero() && !kept.start.IsZero() {
		endSteady(producersStopped)
	}
	close(stopSampler)
	sampler.Wait()
	if sampleErr := errors.Join(rowsErr, samplerErr); sampleErr != nil {
		err = errors.Join(fmt.Errorf("load workload: sampler: %w", sampleErr), err)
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
	fence, err := w.lastStored(ctx, eventContext.bound())
	if err != nil {
		return err
	}
	if err := w.tracker.DrainTo(ctx, fence); err != nil {
		return err
	}
	if err := w.settleDeliveries(ctx, sessions, firstSeq); err != nil {
		return err
	}
	settled = time.Now().UTC()
	var settle DriverSettle
	if last && w.driver().observed() {
		settle = DriverSettle{Phase: phase.Name, Step: index, ProducersStoppedAt: producersStopped, Fence: fence, SettledAt: settled,
			Outstanding: []LostDelivery{}, Absent: []string{}}
		away := w.ledger.awaySessions()
		settle.LiveWork = (DeliveryAccounting{Away: away, OnTheWay: w.oc.Run.Settle, Each: func(outcome DeliveryOutcome, d LostDelivery) {
			if outcome == DeliveryLost {
				settle.Outstanding = append(settle.Outstanding, d)
			}
		}}).CountStorageToReceipt(w.tracker.StoredAfter(firstSeq), w.ledger, sessions.Transcripts())
		settle.Absent = append(settle.Absent, slices.Sorted(maps.Keys(away))...)
	}
	factor, err := strconv.ParseFloat(profile.Scale, 64)
	if err != nil {
		factor = 1
	}
	w.mu.Lock()
	publishAcks, fetches := w.publishAcks.within(rampEnd, ended), w.fetchTimes.within(rampEnd, ended)
	w.mu.Unlock()
	w.keepFetchTimes(phase.Name, index, fetches)
	if err := w.collectStep(ctx, phase.Name, index, factor, publishAcks, fetches); err != nil {
		return err
	}
	if w.audit != nil {
		if err := w.audit.engine.CloseStep(ctx, phase.Name, index); err != nil {
			return err
		}
	}
	if _, err = w.sampleConsumers(ctx, time.Time{}); isSampleMissed(err) {
		return nil
	}
	if err == nil && last && w.driver().observed() {
		w.recordMu.Lock()
		settle.Consumers = w.lastConsumers
		w.recordMu.Unlock()
		w.stepSettle = settle
	}
	return err
}

type sessionPaths struct {
	w           *loadWorkload
	sessions    *workloadSessions
	client      *listenerclient.Client
	id          string
	role, topic string
	fence       uint64
	marker      string
	sends       atomic.Int64
}

func (w *loadWorkload) openPaths(ctx context.Context, sessions *workloadSessions, id string) (*sessionPaths, error) {
	spec, ok := sessions.spec(id)
	if !ok {
		return nil, fmt.Errorf("load workload: session %s is absent", id)
	}
	p := &sessionPaths{w: w, sessions: sessions, client: w.clients[spec.Listener], id: id,
		role: "load-paths-" + id, topic: "notifications.team.load-paths." + id, fence: w.tracker.LastObservedSeq(), marker: w.eventMarker("the paths of " + id)}
	if err := w.bindRole(ctx, sessions, p.role, id); err != nil {
		return nil, err
	}
	if !slices.Contains(spec.Topics, p.topic) {
		if err := sessions.FollowTopics(ctx, id, append(slices.Clone(spec.Topics), p.topic)); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *sessionPaths) Send(ctx context.Context, path string) error {
	body := listenerwire.MessageBody{Source: "agent", Message: fmt.Sprintf("%s, %s message %d", p.marker, path, p.sends.Add(1))}
	switch path {
	case pathDirect:
		return p.client.Send(ctx, listenerwire.SendRequest{MessageBody: body, TargetSession: p.id})
	case pathRole:
		return p.client.Publish(ctx, listenerwire.PublishRequest{MessageBody: body, Topic: contracts.RoleTopicPrefix + p.role})
	case pathTopic:
		return p.client.Publish(ctx, listenerwire.PublishRequest{MessageBody: body, Topic: p.topic})
	}
	return fmt.Errorf("load workload: a session has no %s path", path)
}

func (p *sessionPaths) Stored(ctx context.Context) ([]PathMessage, error) {
	stored, err := p.w.markedStored(ctx, p.fence, p.marker, func(subject string) bool { return subject == p.topic || onAgentSubject(subject, p.id) })
	messages := make([]PathMessage, len(stored))
	for i, message := range stored {
		messages[i] = PathMessage{SessionID: p.id, Path: p.w.tracker.path(message.StreamSeq), Stored: message}
	}
	return messages, err
}

func (p *sessionPaths) Close() {
	p.sessions.mu.Lock()
	defer p.sessions.mu.Unlock()
	delete(p.sessions.roles, p.role)
}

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
	if err := sessions.ListenerSessions.BindRole(ctx, id, role); err != nil {
		return err
	}
	sessions.mu.Lock()
	sessions.roles[role] = id
	sessions.mu.Unlock()
	return nil
}

func (w *loadWorkload) settleDeliveries(ctx context.Context, sessions *workloadSessions, firstSeq uint64) error {
	bound := w.oc.Run.Settle
	if bound <= 0 {
		return nil
	}
	began := time.Now()
	until := began.Add(bound)
	var lost []LostDelivery
	accounting := DeliveryAccounting{Away: w.ledger.awaySessions(), OnTheWay: bound, Each: func(outcome DeliveryOutcome, d LostDelivery) {
		if outcome == DeliveryLost {
			lost = append(lost, d)
		}
	}}
	early := map[string]time.Duration{}
	defer func() {
		for id, interval := range early {
			_ = sessions.SetRegistrationInterval(id, interval)
		}
	}()
	for {
		stored := w.tracker.StoredAfter(firstSeq)
		if len(stored) == 0 {
			return nil
		}
		lost = lost[:0]
		counts := accounting.CountStorageToReceipt(stored, w.ledger, sessions.Transcripts())
		if counts.Lost == 0 || !time.Now().Before(until) {
			return nil
		}
		if time.Since(began) >= settleHeartbeatAfter {
			for _, id := range owedSessions(lost) {
				if spec, known := sessions.spec(id); known && early[id] == 0 && sessions.SetRegistrationInterval(id, DefaultRegistrationInterval) == nil {
					early[id] = sessionKeepAlive(spec)
				}
			}
		}
		w.progress.polled()
		if err := w.lastEvent.sleep(ctx, min(100*time.Millisecond, time.Until(until))); err != nil {
			return err
		}
	}
}

const settleHeartbeatAfter = 10 * time.Second

func owedSessions(lost []LostDelivery) []string {
	var ids []string
	for _, d := range lost {
		ids = append(ids, d.SessionID)
		if d.OwedTo != "" {
			ids = append(ids, d.OwedTo)
		}
	}
	return ids
}

func (w *loadWorkload) faultContext(sessions *workloadSessions, e *EventContext) *FaultContext {
	return &FaultContext{ReadListenerMetrics: w.readListenerMetrics, CountAtSendBuild: w.countAtSendBuild,
		DropBuild: w.dropBuild, DropStreamID: w.dropStreamID, ReadListenerDiscards: w.readListenerDiscards,
		LosePublishAnswer: w.losePublishAnswer(sessions, e), PauseFormerHolder: w.pauseFormerHolder(sessions, e),
		TransferUnreadMail: w.transferUnreadMail(sessions, e), ExpireStream: w.expireStream(sessions, e)}
}

const (
	faultMessages      = driveRoleMessages
	faultForwardWait   = 10 * time.Second
	faultExpiryAge     = 10 * time.Second
	faultExpiryWait    = 20 * time.Second
	faultKeeperPeriod  = 30 * time.Second
	faultFinalizeBound = 2*faultKeeperPeriod + 30*time.Second
	faultMetricsBound  = 30 * time.Second
)

func (w *loadWorkload) eventMarker(name string) string {
	return fmt.Sprintf("load event %d (%s): %s", w.readID.Add(1), harnessdrop.ControlMarker, name)
}

func faultMarker(name string, seed int64, at time.Time) string {
	return fmt.Sprintf("fault %s (%s) seed %d at %d", name, harnessdrop.ControlMarker, seed, at.UnixNano())
}

func (w *loadWorkload) markedMessages(ctx context.Context, fence uint64, marker string, on func(subject string) bool) ([]FaultMessage, error) {
	found := []FaultMessage{}
	err := w.eachMarked(ctx, fence, marker, on, func(m StoredMessage, data []byte) {
		found = append(found, FaultMessage{Send: faultTextNumber(data, marker), StreamSeq: m.StreamSeq, Subject: m.Subject, EventID: m.EventID, SenderSession: m.SenderSession, StoredAt: m.StoredAt})
	})
	return found, err
}

func (w *loadWorkload) markedStored(ctx context.Context, fence uint64, marker string, on func(subject string) bool) ([]StoredMessage, error) {
	var found []StoredMessage
	err := w.eachMarked(ctx, fence, marker, on, func(m StoredMessage, _ []byte) { found = append(found, m) })
	return found, err
}

func (w *loadWorkload) eachMarked(ctx context.Context, fence uint64, marker string, on func(subject string) bool, take func(StoredMessage, []byte)) error {
	if _, err := w.drainStream(ctx); err != nil {
		return err
	}
	for _, m := range w.tracker.storedAfterMatching(fence, on) {
		raw, err := w.legacy.GetMsg(bus.Stream, m.StreamSeq, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read stored message %d: %w", m.StreamSeq, err)
		}
		if bytes.Contains(raw.Data, []byte(marker)) {
			take(m, raw.Data)
		}
	}
	return nil
}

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

func publishMarked(ctx context.Context, sessions *workloadSessions, act *StoreFaultAct, sender string, first, count int) {
	for i := first; i < first+count; i++ {
		err := sessions.ListenerSessions.SendRole(ctx, sender, act.Role, faultText(act.Marker, i))
		act.Sends = append(act.Sends, faultSend(i, sender, contracts.RoleTopicPrefix+act.Role, err, time.Now().UTC()))
	}
}

func roleFaultSubject(role, former, next string) func(string) bool {
	return func(subject string) bool {
		if kept, _, ok := bus.ParseKeptRoleSubject(subject); ok {
			return kept == role
		}
		return onAgentSubject(subject, former) || onAgentSubject(subject, next)
	}
}

func (w *loadWorkload) storedThroughHandover(ctx context.Context, sessions *workloadSessions, act *StoreFaultAct, former, next string) error {
	until := time.Now().Add(faultForwardWait)
	for {
		stored, err := w.markedMessages(ctx, act.Fence, act.Marker, roleFaultSubject(act.Role, former, next))
		act.Stored = stored
		if err != nil {
			return err
		}
		handovers, _ := faultHandovers(stored, faultReceipts(sessions.Transcripts(), stored, act.Target))
		owed := slices.ContainsFunc(handovers, func(message FaultHandover) bool { return message.ReceivedBy == nil && message.Forward == nil })
		if !owed || !time.Now().Before(until) {
			return nil
		}
		if err := workloadSleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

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

func reconnectTarget(sessions *workloadSessions) func(context.Context, StoreFaultAct) error {
	return func(ctx context.Context, act StoreFaultAct) error {
		if act.DisconnectedAt == nil || act.ReconnectedAt != nil {
			return nil
		}
		return sessions.ReconnectSession(ctx, act.Target)
	}
}

func (w *loadWorkload) losePublishAnswer(sessions *workloadSessions, e *EventContext) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) (err error) {
			sender := sessions.otherSession()
			target := sessions.otherSession(sender)
			if sender == "" || target == "" {
				return errors.New("lost_publish_answer needs two running sessions that read their frames")
			}
			held, err := e.hold(ctx, target)
			if err != nil {
				return err
			}
			defer held.release()
			spec, _ := sessions.spec(sender)
			listener := w.clients[spec.Listener]
			if listener == nil {
				return fmt.Errorf("no client of listener %s, %s's", spec.Listener, sender)
			}
			address, err := url.Parse(listener.URL)
			if err != nil {
				return err
			}
			follower, _ := sessions.spec(target)
			topic := "notifications.team.load-fault." + target
			if err := sessions.FollowTopics(ctx, target, append(slices.Clone(follower.Topics), topic)); err != nil {
				return err
			}
			defer func() { err = errors.Join(err, sessions.FollowTopics(ctx, target, follower.Topics)) }()
			hop, err := newAnswerHop(address, e.bound())
			if err != nil {
				return err
			}
			act.Target, act.Marker = target, faultMarker("lost_publish_answer", w.oc.Run.Run.Seed, act.ActedAt)
			if act.Fence, err = w.drainStream(ctx); err != nil {
				return errors.Join(err, hop.Close())
			}
			body := agentMessage(sender, faultText(act.Marker, 0))
			body.DedupeKey = fmt.Sprintf("load-fault-lost-answer-%d", act.ActedAt.UnixNano())
			client := &listenerclient.Client{URL: hop.URL(), Token: listener.Token, HTTP: listener.HTTP}
			publishErr := client.Publish(ctx, listenerwire.PublishRequest{MessageBody: body, Topic: topic})
			act.Sends = append(act.Sends, faultSend(0, sender, topic, publishErr, time.Now().UTC()))
			closeErr := hop.Close()
			if answers := hop.Answers(); len(answers) > 0 {
				act.ListenerStatus = &answers[0]
			}
			if closeErr != nil {
				return fmt.Errorf("the answer hop: %w", closeErr)
			}
			if act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool { return subject == topic }); err != nil {
				return err
			}
			return awaitReceipts(ctx, sessions, act.Stored, target)
		}}},
		Committed: w.committedRead(false),
	}
}

func awaitReceipts(ctx context.Context, sessions *workloadSessions, stored []FaultMessage, target string) error {
	until := time.Now().Add(faultForwardWait)
	for len(faultReceipts(sessions.Transcripts(), stored, target)) < len(stored) && time.Now().Before(until) {
		if err := workloadSleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

func (w *loadWorkload) pauseFormerHolder(sessions *workloadSessions, e *EventContext) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) error {
			role, former, next, sender, err := faultRoleSessions(sessions)
			if err != nil {
				return err
			}
			held, err := e.hold(ctx, former, next)
			if err != nil {
				return err
			}
			defer held.release()
			act.Role, act.Target, act.Marker = role, former, faultMarker("paused_former_holder", w.oc.Run.Run.Seed, act.ActedAt)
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
			if err := w.storedThroughHandover(ctx, sessions, act, former, next); err != nil {
				return err
			}
			act.HoldersAfter, err = w.readRoleClaim(ctx, role)
			return err
		}}},
		Committed: w.committedRead(true),
		Restore:   reconnectTarget(sessions),
	}
}

func (w *loadWorkload) transferUnreadMail(sessions *workloadSessions, e *EventContext) StoreFaultInjector {
	return StoreFaultInjector{
		Steps: []StoreFaultStep{{Run: func(ctx context.Context, act *StoreFaultAct) error {
			role, former, next, sender, err := faultRoleSessions(sessions)
			if err != nil {
				return err
			}
			held, err := e.hold(ctx, former, next)
			if err != nil {
				return err
			}
			defer held.release()
			act.Role, act.Target, act.Marker = role, former, faultMarker("role_transfer_unread_mail", w.oc.Run.Run.Seed, act.ActedAt)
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
			return w.storedThroughHandover(ctx, sessions, act, former, next)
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

func giveResumePoint(ctx context.Context, sessions *workloadSessions, e *EventContext, target string) error {
	if _, err := sessions.resumePoint(target); err == nil {
		return nil
	}
	if _, err := e.StoreMessages(ctx, instancesOf(e.liveReplicas()), []string{target}, 1); err != nil {
		return err
	}
	until := time.Now().Add(faultForwardWait)
	for {
		_, err := sessions.resumePoint(target)
		if err == nil || !time.Now().Before(until) {
			return err
		}
		if err := workloadSleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

func (w *loadWorkload) expireStream(sessions *workloadSessions, e *EventContext) StoreFaultInjector {
	committed := w.committedRead(false)
	held := &heldTurns{}
	return StoreFaultInjector{
		Steps: []StoreFaultStep{
			{Run: func(ctx context.Context, act *StoreFaultAct) (err error) {
				target := sessions.otherSession()
				sender := sessions.otherSession(target)
				if target == "" || sender == "" {
					return errors.New("expired_or_restored_stream needs two running sessions that read their frames")
				}
				holding, err := e.hold(ctx, target)
				if err != nil {
					return err
				}
				held = holding
				defer func() {
					if err != nil {
						held.release()
					}
				}()
				act.Target, act.Marker = target, faultMarker("expired_or_restored_stream", w.oc.Run.Run.Seed, act.ActedAt)
				if err := giveResumePoint(ctx, sessions, e, target); err != nil {
					return err
				}
				if err := sessions.DisconnectSession(ctx, target); err != nil {
					return err
				}
				act.DisconnectedAt = new(time.Now().UTC())
				if act.Resume, err = sessions.resumePoint(target); err != nil {
					return err
				}
				if act.Fence, err = w.drainStream(ctx); err != nil {
					return err
				}
				for i := range faultMessages {
					sendErr := sessions.ListenerSessions.SendDirect(ctx, sender, target, faultText(act.Marker, i))
					act.Sends = append(act.Sends, faultSend(i, sender, target, sendErr, time.Now().UTC()))
				}
				act.Stored, err = w.markedMessages(ctx, act.Fence, act.Marker, func(subject string) bool { return onAgentSubject(subject, target) })
				return err
			}},
			{After: cmp.Or(w.opts.ExpiryWait, faultExpiryWait), Run: func(ctx context.Context, act *StoreFaultAct) error {
				defer held.release()
				stream, err := w.js.Stream(ctx, bus.Stream)
				if err != nil {
					return fmt.Errorf("open the stream: %w", err)
				}
				before, err := stream.Info(ctx)
				if err != nil {
					return fmt.Errorf("read the stream's MaxAge before the change: %w", err)
				}
				read := &StreamExpiryRead{MaxAgeBefore: before.Config.MaxAge, DuplicatesBefore: before.Config.Duplicates, FirstSeqBefore: before.State.FirstSeq,
					Gone: []uint64{}, Remaining: []uint64{}}
				act.Expiry = read
				age := cmp.Or(w.opts.ExpiryAge, faultExpiryAge)
				if read.MaxAgeBefore != 0 && read.MaxAgeBefore <= age {
					return fmt.Errorf("the stream's MaxAge %v is already at most %v", read.MaxAgeBefore, age)
				}
				config := before.Config
				config.MaxAge = age
				config.Duplicates = min(config.Duplicates, age)
				if _, err := w.js.UpdateStream(ctx, config); err != nil {
					return fmt.Errorf("lower the stream's MaxAge: %w", err)
				}
				read.LoweredAt = time.Now().UTC()
				after, err := stream.Info(ctx)
				if err != nil {
					return fmt.Errorf("read the stream's MaxAge after the change: %w", err)
				}
				read.MaxAgeSet, read.DuplicatesSet, read.FirstSeqAfter = after.Config.MaxAge, after.Config.Duplicates, after.State.FirstSeq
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

func (w *loadWorkload) committedRead(roleMoves bool) func(context.Context, StoreFaultAct) (StoreFaultCommitted, error) {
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
		if roleMoves {
			next := ""
			if act.Claim != nil {
				next = act.Claim.Session
			}
			copies, err := w.markedMessages(ctx, act.Fence, act.Marker, roleFaultSubject(act.Role, act.Target, next))
			for _, m := range copies {
				if !held[m.StreamSeq] {
					read.Copies = append(read.Copies, m)
				}
			}
			if err != nil {
				read.At = time.Now().UTC()
				return read, fmt.Errorf("the scan for the role's copies: %w", err)
			}
		}
		read.At = time.Now().UTC()
		return read, nil
	}
}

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
		asked := time.Now().UTC()
		body, err := client.Metrics(ctx)
		at := time.Now().UTC()
		if err != nil {
			return reads, fmt.Errorf("count_at_send: listener %s's /metrics (%s): %w", replica.InstanceID, when, err)
		}
		if len(body) == 0 {
			return reads, fmt.Errorf("count_at_send: listener %s answered an empty /metrics (%s)", replica.InstanceID, when)
		}
		ref, err := w.storeRead(ctx, replica.InstanceID, "/metrics-"+when, body)
		if err != nil {
			return reads, err
		}
		reads = append(reads, ListenerMetricsRead{InstanceID: replica.InstanceID, AskedAt: asked, At: at, Body: body, Object: ref})
	}
	return reads, nil
}

func (w *loadWorkload) countAtSendBuild() (any, error) {
	replicas := w.liveReplicas()
	if len(replicas) == 0 {
		return nil, errors.New("count_at_send: no live listener")
	}
	w.oc.Recorder.mu.Lock()
	results := slices.Clone(w.oc.Recorder.builds)
	w.oc.Recorder.mu.Unlock()
	return w.oc.Run.countAtSendBuilds(results, instancesOf(replicas))
}

type countAtSendBuild struct {
	Program      string   `json:"program"`
	Commit       *string  `json:"commit"`
	Digest       *string  `json:"digest"`
	Tags         []string `json:"tags"`
	BinarySHA256 string   `json:"binary_sha256"`
	Instances    []string `json:"instances"`
}

func (run *EffectiveRun) countAtSendBuilds(results []BuildResult, listeners []string) (any, error) {
	var builds []countAtSendBuild
	for _, listener := range listeners {
		program, _, ok := run.generationOf(listener)
		if !ok {
			return nil, fmt.Errorf("count_at_send: listener %s is no generation of the run", listener)
		}
		index := slices.IndexFunc(results, func(r BuildResult) bool { return r.Program == program.Program && r.Drive == "" })
		if index < 0 {
			return nil, fmt.Errorf("count_at_send: listener %s runs no recorded build of %s", listener, program.Program)
		}
		result := results[index]
		if !slices.Contains(result.Tags, faultBuildTag) {
			return nil, fmt.Errorf("count_at_send: listener %s runs the %s build with tags %v, without %s", listener, result.Program, result.Tags, faultBuildTag)
		}
		if result.BinarySHA256 == nil {
			return nil, fmt.Errorf("count_at_send: the %s build records no binary SHA-256", result.Program)
		}
		if i := slices.IndexFunc(builds, func(b countAtSendBuild) bool { return b.Program == result.Program }); i >= 0 {
			builds[i].Instances = append(builds[i].Instances, listener)
			continue
		}
		builds = append(builds, countAtSendBuild{Program: result.Program, Commit: result.Commit, Digest: result.Digest, Tags: result.Tags,
			BinarySHA256: *result.BinarySHA256, Instances: []string{listener}})
	}
	return builds, nil
}

func listenerConnectionName(instanceID string) string {
	return "envoy-listener " + instanceID
}

func programClientNames(program RunProgram, generation RunGeneration) []string {
	switch {
	case program.Program == programProbe:
		return []string{probeConnectionName, sessionConnectionName(probeSessionID(generation.InstanceID))}
	case program.Program == programDispatch:
		return []string{
			"dispatch", "dispatch-agent-stream", "dispatch-ci-intake", "dispatch-ci-record-watch", "dispatch-intake",
			"dispatch-job-intake", "dispatch-legion-intake", "dispatch-private-projects",
		}
	case program.Edge:
		return []string{listenerConnectionName(generation.InstanceID), "envoy-session-consumers", "envoy-relay-sockets"}
	}
	return []string{listenerConnectionName(generation.InstanceID), "envoy-session-consumers", "envoy-role-lane"}
}

func (w *loadWorkload) recordConnectionNames(ctx context.Context) error {
	w.recordMu.Lock()
	programs := slices.DeleteFunc(slices.Clone(w.programs), func(p map[string]any) bool { return p["measured"] != true && p["drive"] == nil })
	w.recordMu.Unlock()
	for _, program := range programs {
		names, err := w.connectionNames(ctx, program["nats_user"].(string))
		if err != nil {
			return fmt.Errorf("load workload: the connection names of %s: %w", program["instance_id"], err)
		}
		w.recordMu.Lock()
		names = append(names, program["connection_names"].([]string)...)
		slices.Sort(names)
		program["connection_names"] = slices.Compact(names)
		w.recordMu.Unlock()
	}
	return nil
}

func (w *loadWorkload) connectionNames(ctx context.Context, user string) ([]string, error) {
	names := []string{}
	query := url.Values{"auth": {"true"}, "state": {"any"}, "limit": {"4096"}, "user": {user}}.Encode()
	for _, server := range w.opts.Servers {
		readCtx, cancel := context.WithTimeout(ctx, driveRequestWait)
		raw, err := w.monitorRead(readCtx, server, "/connz?"+query)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%s /connz: %w", server.Name, err)
		}
		var connz struct {
			Total       int `json:"total"`
			Connections []struct {
				Name string `json:"name"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(raw, &connz); err != nil {
			return nil, fmt.Errorf("%s /connz: %w", server.Name, err)
		}
		if len(connz.Connections) < connz.Total {
			return nil, fmt.Errorf("%s /connz lists %d of the %d connections of %s", server.Name, len(connz.Connections), connz.Total, user)
		}
		for _, connection := range connz.Connections {
			names = append(names, connection.Name)
		}
	}
	return names, nil
}

func auditConnectionName(server string) string {
	return HarnessAuditUser + "-" + server
}

func sessionConnectionName(id string) string {
	return "session " + id
}

func harnessAuditClients(servers []string, observed bool) map[string]string {
	known := map[string]string{HarnessAdminUser: ProgramHarness, HarnessSysUser: ProgramHarness, HarnessNOJSUser: ProgramHarness}
	for _, server := range servers {
		known[auditConnectionName(server)] = ProgramHarness
	}
	if observed {
		known[HarnessObserverUser] = ProgramObserver
	}
	return known
}

// auditPendingLimits are those of each audit subscription: the run file's, or else NATS's own.
func auditPendingLimits(run *RunFile) (AuditPendingLimitsRecord, error) {
	limits := AuditPendingLimitsRecord{Msgs: nats.DefaultSubPendingMsgsLimit, Bytes: nats.DefaultSubPendingBytesLimit}
	if set := run.Audit.PendingLimits; set != nil {
		limits = AuditPendingLimitsRecord{Msgs: set.Msgs, Bytes: set.Bytes}
	}
	if value, ok := run.Knobs["audit_pending_limit"]; ok {
		limit, err := knobCount(value)
		if err != nil || limit == 0 {
			return limits, fmt.Errorf("load audit: knob audit_pending_limit %v is not a count above 0", value)
		}
		limits.Msgs = limit
	}
	return limits, nil
}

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
			urls = append(urls, fmt.Sprintf("nats://127.0.0.1:%d", server.ClientPort))
			monitors[server.Name] = fmt.Sprintf("http://127.0.0.1:%d", server.MonitorPort)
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
	known := harnessAuditClients(names, w.driver().observed())
	programs := map[string]AuditProgram{}
	for _, program := range w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			programs[generation.NATSUser] = AuditProgram{InstanceID: generation.InstanceID, ClientNames: programClientNames(program, generation)}
		}
	}
	for _, user := range w.auth.Users {
		if user.Program == ProgramSession {
			known[sessionConnectionName(user.InstanceID)] = ProgramSession
		}
	}
	limits, err := auditPendingLimits(&w.oc.Run.Run)
	if err != nil {
		return err
	}
	pending := AuditConnectionConfig{User: HarnessAuditUser, Password: w.secret, PendingMsgs: limits.Msgs, PendingBytes: limits.Bytes}
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: names, Accounts: w.auth.Accounts(), NoJetStreamAccounts: noJS, KnownClients: known, Programs: programs,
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
	unlisted := ""
	if skip, _ := knobs["audit_skip_readiness"].(bool); skip {
		unlisted = names[0]
	}
	for _, server := range w.opts.Servers {
		cfg := pending
		cfg.Server, cfg.URL, cfg.SubscribeLater = server.Name, fmt.Sprintf("nats://127.0.0.1:%d", server.ClientPort), server.Name == unlisted
		conn, err := connect(cfg, engine)
		if err != nil {
			return err
		}
		a.conns = append(a.conns, conn)
		if err := engine.Attach(conn); err != nil {
			return err
		}
	}
	if unlisted != "" {
		return engine.RecordUnlistedQuietPoint(ctx, unlisted)
	}
	if err := engine.CheckReadiness(ctx); err != nil {
		return err
	}
	return engine.RecordQuietPoint(ctx)
}

func (a *workloadAudit) close() {
	for _, conn := range a.conns {
		_ = conn.Close()
	}
	if a.system != nil {
		a.system.Close()
	}
}

func (w *loadWorkload) finishAudit(ctx context.Context) error {
	return w.audit.engine.DrainAndClose(ctx, AuditShutdown{
		StopProducers:  w.stopPrograms,
		AwaitListeners: w.awaitPrograms,
		StopObservers:  w.stopObservers,
	})
}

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
	return w.emitCited(ctx, eventRow, record)
}

const evaluatorStopBound = 30 * time.Second

type workloadEvaluator struct {
	engine  *Evaluator
	started bool
	stopped bool
	cancel  context.CancelFunc
	read    chan error
}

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

func (w *loadWorkload) startEvaluator(ctx context.Context) error {
	e := w.evaluator
	if err := e.engine.Start(ctx); err != nil {
		return err
	}
	e.started = true
	w.sampleMu.Lock()
	w.measureChild(evaluatorInstanceID, evaluatorProgram, e.engine.child)
	w.sampleMu.Unlock()
	for _, m := range e.engine.Record().MetricsAtStart {
		if m.Body == nil {
			continue
		}
		if _, err := w.oc.Recorder.Store.InsertOnce(ctx, metricsAtStartObject(m.InstanceID), octetStream, m.Body); err != nil {
			return err
		}
	}
	readCtx, cancel := context.WithCancel(ctx)
	e.cancel, e.read = cancel, make(chan error, 1)
	go func() { e.read <- e.engine.Read(readCtx) }()
	return nil
}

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
	return errors.Join(append(errs, w.recordConnectionNames(ctx))...)
}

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

const noJSPoll = 5 * time.Second

type noJSShare struct {
	calls              uint64
	requests, answered int
	unanswered         error
}

func paceNoJSRequests(ctx context.Context, share float64, remaining time.Duration, calls func(context.Context) (uint64, error), request func(context.Context) error) (noJSShare, error) {
	var sent noJSShare
	end := time.Now().Add(remaining)
	for {
		counted, err := calls(ctx)
		if err != nil {
			return sent, err
		}
		if counted == 0 {
			return sent, errors.New("the step has made no JetStream API call to take a share of")
		}
		sent.calls = counted
		for due := int(math.Ceil(share * float64(counted))); sent.requests < due; {
			sent.requests++
			err := request(ctx)
			switch {
			case err == nil:
				sent.answered++
			case ctx.Err() != nil:
				return sent, ctx.Err()
			case sent.unanswered == nil:
				sent.unanswered = err
			}
		}
		if time.Until(end) <= noJSPoll {
			return sent, nil
		}
		if err := workloadSleep(ctx, noJSPoll); err != nil {
			return sent, err
		}
	}
}

const (
	noJSConnectWait    = 5 * time.Second
	noJSRequestSubject = authJSAPI + "INFO"
)

// noJSDetail is the evidence of a nojs_requests event. Calls counts the step's calls as the event saw them.
type noJSDetail struct {
	Account   string   `json:"account"`
	Answered  int      `json:"answered"`
	Requests  int      `json:"requests"`
	ShareSent *float64 `json:"share_sent,omitempty"`
	Calls     uint64   `json:"step_calls"`
	Subject   string   `json:"subject"`
	User      string   `json:"user"`
}

func noJSDetailOf(requests, answered int, calls uint64) noJSDetail {
	detail := noJSDetail{Account: AccountNOJS, Answered: answered, Requests: requests, Calls: calls, Subject: noJSRequestSubject, User: HarnessNOJSUser}
	if calls > 0 {
		detail.ShareSent = new(float64(requests) / float64(calls))
	}
	return detail
}

func (w *loadWorkload) sendNoJSRequests(ctx context.Context, share float64, remaining time.Duration) (NoJSRequests, error) {
	conn, err := nats.Connect(w.natsURLs(HarnessNOJSUser), nats.Name(HarnessNOJSUser), nats.Timeout(noJSConnectWait))
	if err != nil {
		return NoJSRequests{}, fmt.Errorf("nojs_requests: connect as %s: %w", HarnessNOJSUser, err)
	}
	defer conn.Close()
	from, started, received := w.audit.engine.boundaryAPITotal(), time.Now(), w.audit.engine.NOJSAdvisories()
	sent, err := paceNoJSRequests(ctx, share, remaining, func(ctx context.Context) (uint64, error) {
		now, err := w.auditAPITotal(ctx)
		return now - min(from, now), err
	}, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err := requestNATS(ctx, conn, noJSRequestSubject, nil)
		return err
	})
	took := max(time.Since(started), time.Microsecond)
	advisories := func() int { return int(w.audit.engine.NOJSAdvisories() - received) }
	for until := time.Now().Add(nojsAdvisoryWait); err == nil && advisories() < sent.answered && time.Now().Before(until); {
		err = workloadSleep(ctx, 10*time.Millisecond)
	}
	result := NoJSRequests{Requests: sent.requests, Advisories: advisories(), RatePerS: float64(sent.requests) / took.Seconds(), Evidence: []EventEvidence{{
		Kind: "nojs_requests", At: time.Now().UTC(), Detail: string(workloadRaw(noJSDetailOf(sent.requests, sent.answered, sent.calls))),
	}}}
	if err != nil {
		return result, fmt.Errorf("nojs_requests: %w", err)
	}
	if sent.answered < sent.requests {
		return result, fmt.Errorf("nojs_requests: %d of %d requests from %s had no answer: %w", sent.requests-sent.answered, sent.requests, AccountNOJS, sent.unanswered)
	}
	return result, nil
}

func stepHasDrive(events []ScheduledEvent) bool {
	kinds := RegisteredEventMakers()
	return slices.ContainsFunc(events, func(event ScheduledEvent) bool { return kinds[event.Name] == "drive" })
}

func (w *loadWorkload) driveHooks(e *EventContext, sessions *workloadSessions) *DriveHooks {
	hooks := &DriveHooks{Knobs: w.oc.Run.Run.Knobs, OwnBuilds: map[string]string{}, Interest: w.interestHooks(e), Handback: w.handbackHooks(e), RoleLane: w.roleLaneHooks(e)}
	if build, ok := buildFor(w.oc.Run.Builds, programListener, ""); ok {
		hooks.Build = build.revision()
	}
	for drive, programs := range driveStarts {
		if build, ok := buildFor(w.oc.Run.Builds, programs[0], drive); ok {
			hooks.OwnBuilds[drive] = build.revision()
		}
	}
	var mention *mentionPair
	hooks.Logs = func(ctx context.Context, program string) ([]ProgramLog, error) {
		if program == programDispatch && mention != nil {
			return w.instanceLogs(ctx, program, mention.dispatch.InstanceID)
		}
		return w.programLogs(ctx, program)
	}
	hooks.Publish = func(ctx context.Context, subject, mark string, data []byte) (uint64, error) {
		return w.publishMark(ctx, e, subject, mark, data)
	}
	hooks.Role = func(ctx context.Context) (DriveRole, func(), error) {
		role, holder := sessions.drivenRole()
		if role == "" {
			return DriveRole{}, nil, errors.New("the step has bound no role")
		}
		other := sessions.otherSession(holder)
		if other == "" {
			return DriveRole{}, nil, fmt.Errorf("no session but %s, %s's holder, reads its frames", holder, role)
		}
		held, err := e.hold(ctx, holder, other)
		if err != nil {
			return DriveRole{}, nil, err
		}
		return DriveRole{Key: role, Holder: holder, OtherSession: other}, held.release, nil
	}
	hooks.RoleHolderKill = func(ctx context.Context) (RoleHolderKillReads, PhaseEndRead[[]DriveMessage], error) {
		return w.roleHolderKill(ctx, e, sessions)
	}
	hooks.HeldMention = func(ctx context.Context, refused AwaitRefusedPublish) (HeldMentionReads, error) {
		_, holder := sessions.drivenRole()
		target := sessions.otherSession(holder)
		if target == "" {
			return HeldMentionReads{}, errors.New("no running session reads its frames")
		}
		held, err := e.hold(ctx, target)
		if err != nil {
			return HeldMentionReads{}, err
		}
		defer held.release()
		if mention, err = w.mentionPair(ctx, e, target); err != nil {
			return HeldMentionReads{}, err
		}
		reads, err := w.heldMention(ctx, e, sessions, target, mention, refused)
		return reads, errors.Join(err, mention.stop(ctx))
	}
	hooks.TwoFailedRequests = func(ctx context.Context) (FailedRequestReads, error) { return w.twoFailedRequests(ctx, e) }
	hooks.ResendInProcess = func(ctx context.Context) (ResendReads, error) {
		return w.resendInProcess(ctx, e)
	}
	hooks.WebhookReplayInProcess = func(ctx context.Context) (InProcessReads, error) {
		return w.webhookReplayInProcess(ctx, e)
	}
	hooks.RoleCopies = func(ctx context.Context, role DriveRole, mark string, original uint64) (PhaseEndRead[RoleCopies], error) {
		return w.roleCopies(ctx, e, sessions, role, mark, original)
	}
	return hooks
}

func (w *loadWorkload) programLogs(ctx context.Context, program string) ([]ProgramLog, error) {
	var instances []string
	if program == programListener {
		for _, replica := range w.liveReplicas() {
			instances = append(instances, replica.InstanceID)
		}
	} else {
		for _, p := range w.oc.Run.Run.Programs {
			if p.Program == program && len(p.Generations) > 0 {
				instances = append(instances, p.Generations[0].InstanceID)
			}
		}
	}
	return w.instanceLogs(ctx, program, instances...)
}

func (w *loadWorkload) instanceLogs(ctx context.Context, program string, instances ...string) ([]ProgramLog, error) {
	reader, ok := w.oc.Recorder.Store.(ObjectReader)
	if !ok {
		return nil, errors.New("load workload: the attempt's store reads nothing back")
	}
	logs := make([]ProgramLog, 0, len(instances))
	for _, instance := range instances {
		w.programMu.RLock()
		child := w.children[instance]
		w.programMu.RUnlock()
		if child == nil {
			return nil, fmt.Errorf("load workload: %s %s has no log to read", program, instance)
		}
		data, err := child.Snapshot(ctx, reader)
		if err != nil {
			return nil, err
		}
		logs = append(logs, ProgramLog{InstanceID: instance, Data: data})
	}
	return logs, nil
}

func (w *loadWorkload) publishMark(ctx context.Context, e *EventContext, subject, mark string, data []byte) (uint64, error) {
	fence, err := w.drainStream(ctx)
	if err != nil {
		return 0, err
	}
	if err := w.publishFlushed(ctx, w.conn, subject, data); err != nil {
		return 0, err
	}
	deadline := time.Now().Add(e.bound())
	for {
		stored, err := w.markedStored(ctx, fence, mark, func(on string) bool { return on == subject })
		if err != nil {
			return 0, err
		}
		if len(stored) > 0 {
			return stored[0].StreamSeq, nil
		}
		if !time.Now().Before(deadline) {
			return 0, fmt.Errorf("the stream stored no message on %s that holds %q within %s", subject, mark, e.bound())
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return 0, err
		}
	}
}

const (
	driveInterestSession = "load-drive-interest"
	driveInterestRole    = "load-drive-interest-role"

	subscribeRoute   = "/v1/interests/subscribe"
	unsubscribeRoute = "/v1/interests/unsubscribe"
)

func interestTopics(n, totalBytes int) ([]string, error) {
	if n < 2 {
		return nil, fmt.Errorf("interest_registration: %d topics, not two or more", n)
	}
	const prefix = "notifications.team.load-drive-interest."
	topics := make([]string, n)
	topics[0] = prefix + "covered.*"
	left := totalBytes - 2 - (n - 1) - 2*n - len(topics[0])
	for i := 1; i < n; i++ {
		topics[i] = prefix + strconv.Itoa(i)
		if i <= n/4 {
			topics[i] = prefix + "covered." + strconv.Itoa(i)
		}
		left -= len(topics[i])
	}
	if left < 0 {
		return nil, fmt.Errorf("interest_registration: %d topics need more than %d bytes", n, totalBytes)
	}
	for i := 1; i < n; i++ {
		pad := left / (n - 1)
		if i <= left%(n-1) {
			pad++
		}
		topics[i] += strings.Repeat("x", pad)
	}
	return topics, nil
}

func recordOfTopics(topics []string) InterestRecordRead {
	read := InterestRecordRead{Topics: len(topics), TopicsBytes: len(workloadRaw(topics))}
	if len(topics) > 0 {
		read.CoveringTopic = topics[0]
		for _, topic := range topics[1:] {
			if subjectMatches(topics[0], topic) {
				read.CoveredTopics++
			}
		}
	}
	return read
}

func (w *loadWorkload) interestHooks(e *EventContext) InterestDriveHooks {
	var topics []string
	var epoch string
	var others map[string]bool
	post := func(ctx context.Context, request, route string, body any) (DriveAnswer, error) {
		_, client, err := w.driveListener()
		if err != nil {
			return DriveAnswer{}, err
		}
		return w.driveRequest(ctx, request, http.MethodPost, client.URL+route, nil, workloadRaw(body)), nil
	}
	subscribe := func(ctx context.Context, request string) (DriveAnswer, error) {
		return post(ctx, request, subscribeRoute, listenerwire.SubscribeRequest{
			SessionID: driveInterestSession, Dir: "/work/" + driveInterestSession, Title: "load " + driveInterestSession,
			Topics: topics, SelfSubscribed: true, Capabilities: []string{},
			Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: epoch},
			ClientInstanceID: epoch,
		})
	}
	storeKeys := func(ctx context.Context) ([]string, error) {
		ctx, cancel := limitedRequest(ctx, natsRequestLimit)
		defer cancel()
		kv, err := w.js.KeyValue(ctx, bus.InterestBucket)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", bus.InterestBucket, err)
		}
		lister, err := kv.ListKeysFiltered(ctx, driveInterestSession, kvchunk.Prefix+">")
		if err != nil {
			return nil, fmt.Errorf("list the keys of %s: %w", bus.InterestBucket, err)
		}
		defer func() { _ = lister.Stop() }()
		var keys []string
		for key := range lister.Keys() {
			if !others[key] {
				keys = append(keys, key)
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("list the keys of %s: %w", bus.InterestBucket, err)
		}
		slices.Sort(keys)
		return slices.Compact(keys), nil
	}
	type interestRow struct {
		Topics []string `json:"topics"`
		layout kvchunk.Layout
		bytes  int
	}
	storedRow := func(ctx context.Context) (*interestRow, error) {
		kv, err := bus.OpenKeyValue(ctx, w.conn, w.legacy, bus.InterestBucket)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", bus.InterestBucket, err)
		}
		entry, err := kv.GetFromLeader(ctx, driveInterestSession)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s's interest record: %w", driveInterestSession, err)
		}
		raw, layout, _, err := kvchunk.Read(ctx, kv, driveInterestSession, entry.Value(), entry.Revision())
		if err != nil {
			return nil, fmt.Errorf("read %s's interest record: %w", driveInterestSession, err)
		}
		row := &interestRow{layout: layout, bytes: len(raw)}
		return row, json.Unmarshal(raw, row)
	}
	return InterestDriveHooks{
		Register: func(ctx context.Context, n, totalBytes int) (DriveAnswer, error) {
			var err error
			if topics, err = interestTopics(n, totalBytes); err != nil {
				return DriveAnswer{}, err
			}
			others = nil
			held, err := storeKeys(ctx)
			if err != nil {
				return DriveAnswer{}, err
			}
			others = map[string]bool{}
			for _, key := range held {
				others[key] = kvchunk.IsChunkKey(key)
			}
			epoch = driveInterestSession + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			return subscribe(ctx, "register")
		},
		Claim: func(ctx context.Context) error {
			_, client, err := w.driveListener()
			if err != nil {
				return err
			}
			return client.SetRole(ctx, driveInterestSession, driveInterestRole, epoch)
		},
		ClaimRevision: func(ctx context.Context) (uint64, error) {
			claim, err := w.readRoleClaim(ctx, driveInterestRole)
			if err != nil {
				return 0, err
			}
			if claim.Holder != driveInterestSession {
				return 0, fmt.Errorf("role %s is held by %q, not %s", driveInterestRole, claim.Holder, driveInterestSession)
			}
			return claim.Revision, nil
		},
		Heartbeat: func(ctx context.Context) (DriveAnswer, error) { return subscribe(ctx, "heartbeat") },
		RemoveInterest: func(ctx context.Context) (DriveAnswer, error) {
			return post(ctx, "remove_interest", unsubscribeRoute, listenerwire.UnsubscribeRequest{SessionID: driveInterestSession})
		},
		Record: func(ctx context.Context) (InterestRecordRead, error) {
			row, err := storedRow(ctx)
			if err != nil || row == nil {
				return InterestRecordRead{}, err
			}
			held := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return !slices.Contains(row.Topics, topic) })
			read := recordOfTopics(held)
			read.Generation, read.Chunks, read.RecordBytes = row.layout.Generation, row.layout.Chunks, row.bytes
			return read, nil
		},
		RowAfterDeregister: func(ctx context.Context) (InterestRowRead, error) {
			row, err := storedRow(ctx)
			if err != nil || row == nil {
				return InterestRowRead{}, err
			}
			return InterestRowRead{Found: true, Topics: len(row.Topics)}, nil
		},
		Keys:       storeKeys,
		SecondCopy: func(ctx context.Context) (InterestCopyRead, error) { return w.interestCopy(ctx, e, topics) },
	}
}

func (w *loadWorkload) interestCopy(ctx context.Context, e *EventContext, topics []string) (InterestCopyRead, error) {
	replicas := w.liveReplicas()
	if len(replicas) < 2 {
		return InterestCopyRead{}, errors.New("the run has no second live listener")
	}
	client := w.clients[replicas[1].InstanceID]
	if client == nil {
		return InterestCopyRead{}, fmt.Errorf("no client of listener %s", replicas[1].InstanceID)
	}
	deadline := time.Now().Add(e.bound())
	for {
		read := InterestCopyRead{Listener: replicas[1].InstanceID}
		raw, status, err := w.call(ctx, http.MethodGet, client.URL+"/v1/interests/"+driveInterestSession, nil)
		if err != nil && status != http.StatusNotFound {
			return read, err
		}
		var row listenerwire.InterestRow
		if err == nil {
			if err := json.Unmarshal(raw, &row); err != nil {
				return read, fmt.Errorf("read the interest %s answers: %w", read.Listener, err)
			}
		}
		held := map[string]bool{}
		for _, topic := range row.Topics {
			held[topic] = true
		}
		for _, topic := range topics {
			if held[topic] {
				read.Topics++
			} else {
				read.Missing++
			}
		}
		if read.Missing == 0 || !time.Now().Before(deadline) {
			return read, nil
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return read, err
		}
	}
}

func (w *loadWorkload) drainStream(ctx context.Context) (uint64, error) {
	info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, namedRequest("read stream "+bus.Stream, err)
	}
	return info.State.LastSeq, w.tracker.DrainTo(ctx, info.State.LastSeq)
}

const driveRoleMessages = 3

func killedHolderSessions(n int) (holder, next string) {
	return fmt.Sprintf("load-drive-killed-holder-%08d", n), fmt.Sprintf("load-drive-next-holder-%08d", n)
}

func (w *loadWorkload) roleHolderKill(ctx context.Context, e *EventContext, sessions *workloadSessions) (kill RoleHolderKillReads, copies PhaseEndRead[[]DriveMessage], err error) {
	replicas := w.liveReplicas()
	if len(replicas) == 0 {
		return kill, nil, errors.New("no live listener")
	}
	w.killedHolders++
	kill.Role = fmt.Sprintf("load-drive-killed-holder-role-%d", w.killedHolders)
	kill.FormerHolder, kill.NextHolder = killedHolderSessions(w.killedHolders)
	driver, first, last := sessions.ListenerSessions, replicas[0].InstanceID, replicas[len(replicas)-1].InstanceID
	for _, spec := range []SessionSpec{
		{ID: kill.FormerHolder, Listener: first, Topics: []string{contracts.LegacyAgentSubject(kill.FormerHolder)}, Policy: AnswerPolicy{Absent: true}},
		{ID: kill.NextHolder, Listener: last, Topics: []string{contracts.LegacyAgentSubject(kill.NextHolder)}, Policy: AnswerPolicy{Settles: true}},
	} {
		if err := driver.StartSession(ctx, spec); err != nil {
			return kill, nil, err
		}
	}
	if err := driver.BindRole(ctx, kill.FormerHolder, kill.Role); err != nil {
		return kill, nil, err
	}
	before, err := w.drainStream(ctx)
	if err != nil {
		return kill, nil, err
	}
	marker := w.eventMarker("role_holder_kill")
	for i := range driveRoleMessages {
		if err := w.clients[first].Publish(ctx, listenerwire.PublishRequest{
			MessageBody: listenerwire.MessageBody{Source: "agent", Message: fmt.Sprintf("%s %d", marker, i)},
			Topic:       contracts.RoleTopicPrefix + kill.Role,
		}); err != nil {
			return kill, nil, err
		}
	}
	stored, err := w.markedStored(ctx, before, marker, func(subject string) bool { return onAgentSubject(subject, kill.FormerHolder) })
	if err != nil {
		return kill, nil, err
	}
	for _, message := range stored {
		if message.EventID != "" {
			kill.Owed = append(kill.Owed, message.EventID)
		}
	}
	if len(kill.Owed) == 0 {
		return kill, nil, fmt.Errorf("no message of %s was stored on %s's own subject", kill.Role, kill.FormerHolder)
	}
	if err := driver.DisconnectSession(ctx, kill.FormerHolder); err != nil {
		return kill, nil, err
	}
	if err := driver.BindRole(ctx, kill.NextHolder, kill.Role); err != nil {
		return kill, nil, err
	}
	sender := sessions.otherSession(kill.FormerHolder, kill.NextHolder)
	if sender == "" {
		return kill, nil, errors.New("role_holder_kill needs a running session that sends to a role with no holder")
	}
	if kill.Kept, err = w.sendToUnheldRole(ctx, e, sessions, sender, fmt.Sprintf("load-drive-unheld-role-%d", w.killedHolders)); err != nil {
		return kill, nil, err
	}
	if err := driver.BindRole(ctx, kill.NextHolder, kill.Kept.Role); err != nil {
		return kill, nil, err
	}
	kill.Kept.NextHolder, kill.Kept.ClaimedAt = kill.NextHolder, time.Now().UTC()
	awaited := slices.Clone(kill.Owed)
	if kill.Kept.EventID != "" {
		awaited = append(awaited, kill.Kept.EventID)
	}
	copies = func(ctx context.Context, frames []FrameTranscript) ([]DriveMessage, error) {
		_, err := w.drainStream(ctx)
		return w.copiesIn(frames, before, func(message StoredMessage) bool { return slices.Contains(awaited, message.EventID) }), err
	}
	for deadline := time.Now().Add(e.bound()); ; {
		received, err := copies(ctx, sessions.Transcripts())
		if err != nil {
			return kill, nil, err
		}
		arrived := func(id string) bool {
			return slices.ContainsFunc(received, func(m DriveMessage) bool { return m.EventID == id })
		}
		if !slices.ContainsFunc(awaited, func(id string) bool { return !arrived(id) }) || !time.Now().Before(deadline) {
			return kill, copies, nil
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return kill, nil, err
		}
	}
}

const driveKeptStoreWait = 10 * time.Second

func (w *loadWorkload) sendToUnheldRole(ctx context.Context, e *EventContext, sessions *workloadSessions, sender, role string) (KeptRoleMessage, error) {
	message := KeptRoleMessage{Role: role, Stored: []RoleMessageStore{}}
	before, err := w.drainStream(ctx)
	if err != nil {
		return message, err
	}
	marker := w.eventMarker("role_holder_kill")
	message.SentAt = time.Now().UTC()
	if err := sessions.ListenerSessions.SendRole(ctx, sender, role, marker); err != nil {
		return message, err
	}
	for deadline := time.Now().Add(driveKeptStoreWait); ; {
		stored, err := w.markedStored(ctx, before, marker, func(string) bool { return true })
		if err != nil {
			return message, err
		}
		if len(stored) > 0 || !time.Now().Before(deadline) {
			for _, copy := range stored {
				message.EventID = copy.EventID
				message.Stored = append(message.Stored, RoleMessageStore{StreamSeq: copy.StreamSeq, Subject: copy.Subject, At: copy.StoredAt})
			}
			return message, nil
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return message, err
		}
	}
}

func (w *loadWorkload) copiesIn(frames []FrameTranscript, after uint64, match func(StoredMessage) bool) []DriveMessage {
	return storedCopies(frames, w.tracker.StoredAfter(after), match)
}

func storedCopies(frames []FrameTranscript, messages []StoredMessage, match func(StoredMessage) bool) []DriveMessage {
	stored := map[uint64]StoredMessage{}
	for _, message := range messages {
		if match(message) {
			stored[message.StreamSeq] = message
		}
	}
	copies := []DriveMessage{}
	for _, frame := range frames {
		message, ok := stored[frame.StreamSeq]
		if !ok {
			continue
		}
		path := ""
		if strings.HasPrefix(message.Subject, bus.KeptRoleSubjectPrefix) {
			path = copyKeptLane
		}
		copies = append(copies, DriveMessage{EventID: frame.EventID, Receiver: frame.SessionID, Path: path, StreamSeq: message.StreamSeq, At: frame.ReceivedAt})
	}
	return copies
}

func (w *loadWorkload) receivedCopies(sessions *workloadSessions, receiver string, after uint64, match func(StoredMessage) bool) []DriveMessage {
	return slices.DeleteFunc(w.copiesIn(sessions.Transcripts(), after, match), func(m DriveMessage) bool { return m.Receiver != receiver })
}

func (w *loadWorkload) roleCopies(ctx context.Context, e *EventContext, sessions *workloadSessions, role DriveRole, mark string, original uint64) (PhaseEndRead[RoleCopies], error) {
	places, scanned := map[uint64]string{original: copyOriginal}, original
	read := func(ctx context.Context, frames []FrameTranscript) (RoleCopies, error) {
		if _, err := w.drainStream(ctx); err != nil {
			return RoleCopies{}, err
		}
		for _, message := range w.tracker.StoredAfter(scanned) {
			if message.RecipientKind == RecipientRole {
				raw, err := w.legacy.GetMsg(bus.Stream, message.StreamSeq, nats.Context(ctx))
				if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
					return RoleCopies{}, fmt.Errorf("read stored message %d: %w", message.StreamSeq, err)
				}
				if err == nil && bytes.Contains(raw.Data, []byte(mark)) {
					places[message.StreamSeq] = copyForwarded
					if strings.HasPrefix(message.Subject, bus.KeptRoleSubjectPrefix) {
						places[message.StreamSeq] = copyKeptLane
					}
				}
			}
			scanned = message.StreamSeq
		}
		copies := RoleCopies{Stored: RoleFrameStores{Original: original}}
		for _, seq := range slices.Sorted(maps.Keys(places)) {
			switch places[seq] {
			case copyKeptLane:
				copies.Stored.Kept = append(copies.Stored.Kept, seq)
			case copyForwarded:
				copies.Stored.Forwarded = append(copies.Stored.Forwarded, seq)
			}
		}
		for _, copy := range w.copiesIn(frames, original-1, func(message StoredMessage) bool { return places[message.StreamSeq] != "" }) {
			copy.EventID, copy.Path = mark, places[copy.StreamSeq]
			if copy.Receiver == role.Holder {
				copies.Holder = append(copies.Holder, copy)
			} else {
				copies.Session = append(copies.Session, copy)
			}
		}
		return copies, nil
	}
	for deadline := time.Now().Add(e.bound()); ; {
		copies, err := read(ctx, sessions.Transcripts())
		if err != nil {
			return nil, err
		}
		if len(copies.Holder) > 0 || !time.Now().Before(deadline) {
			return read, nil
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return nil, err
		}
	}
}

func (s *workloadSessions) drivenRole() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Sorted(maps.Keys(s.roles))
	if len(names) == 0 {
		return "", ""
	}
	return names[0], s.roles[names[0]]
}

func (s *workloadSessions) otherSession(except ...string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first string
	for id, spec := range s.specs {
		if id != "" && !slices.Contains(except, id) && !spec.Policy.Absent && !spec.Revoked && (first == "" || id < first) {
			first = id
		}
	}
	return first
}

const (
	driveMinBound        = 30 * time.Second
	driveRequestWait     = 2 * time.Second
	drivePoll            = 100 * time.Millisecond
	driveLeaderPoll      = 250 * time.Millisecond
	driveInProcessPause  = 500 * time.Millisecond
	driveFreezeHold      = 2 * time.Second
	driveExceptionHold   = time.Minute
	driveExceptionPause  = 2 * time.Second
	driveRegistryWait    = time.Second
	driveUnreadableMode  = `{"delivery":{"mode":"envoyload-drive"}}`
	driveMentionDelivery = "steer"

	driveHeldMentionHold = 75 * time.Second
	driveHeldRetryWait   = 64 * time.Second
	driveSecondCopyWait  = 5 * time.Second
)

func driveBound(e *EventContext) time.Duration {
	return max(e.bound(), driveMinBound)
}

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

func (w *loadWorkload) generationOf(instanceID string) (RunProgram, RunGeneration, bool) {
	return w.oc.Run.generationOf(instanceID)
}

func (run *EffectiveRun) generationOf(instanceID string) (RunProgram, RunGeneration, bool) {
	for _, program := range run.Run.Programs {
		for _, generation := range program.Generations {
			if generation.InstanceID == instanceID {
				return program, generation, true
			}
		}
	}
	return RunProgram{}, RunGeneration{}, false
}

func onAgentSubject(subject, session string) bool {
	own, direct := agentSubjectSession(subject)
	return direct && own == session
}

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
	answer.SentAt = time.Now().UTC()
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
		EventID   string `json:"event_id"`
		Duplicate bool   `json:"duplicate"`
		Code      string `json:"code"`
		Error     string `json:"error"`
	}
	if json.Unmarshal(raw, &fields) == nil {
		answer.EventID, answer.Duplicate, answer.Code, answer.Error = fields.EventID, fields.Duplicate, fields.Code, fields.Error
	}
	return answer
}

func driveAsync(request func() DriveAnswer) <-chan DriveAnswer {
	answer := make(chan DriveAnswer, 1)
	go func() { answer <- request() }()
	return answer
}

func (w *loadWorkload) monitorRead(ctx context.Context, server WorkloadServer, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(server.MonitorPort))+path, nil)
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

func (w *loadWorkload) connectionServer(ctx context.Context, replica ReplicaProcess) (WorkloadServer, error) {
	name := listenerConnectionName(replica.InstanceID)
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
			if connectionOf(connection.Name, name) {
				return server, nil
			}
		}
	}
	return WorkloadServer{}, fmt.Errorf("no server holds the connection %q", name)
}

func connectionOf(held, name string) bool {
	return held == name || strings.HasPrefix(held, name+" ")
}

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
			_, err = requestNATS(askCtx, w.conn, stepdown, request)
			cancel()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s is led by %q, not %s, after %s (last error: %v)", what, leader, server, bound, err)
		}
		if err := workloadSleep(ctx, driveLeaderPoll); err != nil {
			return err
		}
	}
}

type streamFreeze struct {
	w       *loadWorkload
	server  WorkloadServer
	bound   time.Duration
	back    func()
	stopped []string
	once    sync.Once
	err     error
}

func (w *loadWorkload) freezeStream(ctx context.Context, e *EventContext, replica ReplicaProcess, consumers []string, before func(context.Context) error) (*streamFreeze, error) {
	bound := driveBound(e)
	server, err := w.connectionServer(ctx, replica)
	if err != nil {
		return nil, err
	}
	preferred := workloadRaw(map[string]any{"placement": map[string]string{"preferred": server.Name}})
	back := e.away(serviceAway)
	if err := w.moveLeader(ctx, bound, "stream "+bus.Stream, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, preferred, server.Name, w.streamCluster); err != nil {
		return nil, err
	}
	for _, consumer := range consumers {
		if err := w.moveLeader(ctx, bound, "consumer "+consumer, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+consumer, preferred, server.Name,
			func(ctx context.Context) (*nats.ClusterInfo, error) {
				info, err := w.legacy.ConsumerInfo(bus.Stream, consumer, nats.Context(ctx))
				if err != nil {
					return nil, namedRequest("read consumer "+consumer, err)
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
	freeze := &streamFreeze{w: w, server: server, bound: bound, back: back}
	for _, other := range w.opts.Servers {
		if other.Name == server.Name {
			continue
		}
		freeze.stopped = append(freeze.stopped, other.Name)
		if _, err := w.node(ctx, other.Name, "stop"); err != nil {
			return nil, errors.Join(fmt.Errorf("stop %s: %w", other.Name, err), freeze.release(ctx))
		}
	}
	return freeze, nil
}

func (f *streamFreeze) release(ctx context.Context) error {
	f.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.bound)
		defer cancel()
		goOn := time.Now()
		for _, name := range f.stopped {
			if _, err := f.w.node(ctx, name, "continue"); err != nil {
				f.err = errors.Join(f.err, fmt.Errorf("continue %s: %w", name, err))
			}
		}
		if f.err == nil {
			_, f.err = workloadNodes{f.w}.WaitStreamAccepts(ctx)
		}
		f.back()
		if f.err == nil {
			f.err = f.w.awaitLeaders(ctx, f.w.knownStreams(), goOn)
		}
	})
	return f.err
}

func (sess *listenerSession) advertise(ctx context.Context, client *listenerclient.Client, capability string) error {
	sess.mu.Lock()
	request := listenerwire.SubscribeRequest{
		SessionID: sess.id, Dir: "/work/" + sess.id, Title: "load " + sess.id,
		Topics: append([]string{}, sess.topics...), SelfSubscribed: true, Capabilities: []string{capability},
		Plugin: sess.plugin, PluginVersion: sess.pluginVersion,
		Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: sess.epoch},
		ClientInstanceID: sess.instance,
	}
	sess.mu.Unlock()
	_, err := client.Subscribe(ctx, request)
	return err
}

func (w *loadWorkload) heldMention(ctx context.Context, e *EventContext, sessions *workloadSessions, target string, pair *mentionPair, refused AwaitRefusedPublish) (reads HeldMentionReads, err error) {
	reads.Programs = []DriveProgram{pair.dispatch, pair.listener}
	before, err := w.drainStream(ctx)
	if err != nil {
		return reads, err
	}
	marker := w.eventMarker("held_first_delivery_mention")
	if reads.Issue, err = w.routedIssue(ctx, e, pair.base, marker, target, before); err != nil {
		return reads, err
	}
	sess, err := sessions.running(target)
	if err != nil {
		return reads, err
	}
	if err := sess.takeTurn(ctx); err != nil {
		return reads, err
	}
	defer func() { <-sess.turn }()
	if err := sess.advertise(ctx, cmp.Or(pair.client, sess.client), driveMentionDelivery); err != nil {
		return reads, fmt.Errorf("register %s as taking %s: %w", target, driveMentionDelivery, err)
	}
	show := func(step string, at time.Time, detail string) {
		reads.Order = append(reads.Order, HeldMentionMoment{Step: step, At: at.UTC(), Detail: detail})
	}
	comments := pair.base + "/api/v1/issues/" + url.PathEscape(reads.Issue) + "/comments"
	eventText, mentionText := marker+": the held event", marker+": the stored mention"
	restore, err := w.refusePublish(ctx, e, pair.user, contracts.LegacyAgentSubject(target))
	if err != nil {
		return reads, err
	}
	restored := false
	defer func() {
		if !restored {
			err = errors.Join(err, restore(context.WithoutCancel(ctx)))
		}
	}()
	event, err := w.postComment(ctx, comments, map[string]any{"body": eventText})
	if err != nil {
		return reads, fmt.Errorf("comment the held event on %s: %w", reads.Issue, err)
	}
	show(heldEventStored, event.CreatedAt, "comment "+event.ID)
	refusal, err := refused(ctx, contracts.LegacyAgentSubject(target))
	if err != nil {
		return reads, err
	}
	refusedAt, err := refusal.at()
	if err != nil {
		return reads, fmt.Errorf("the time of Dispatch's refused publish: %w", err)
	}
	reads.HeldEvent = refusal.Attrs["event_id"]
	show(heldDeliveryRefused, refusedAt, refusedDetail(refusal))
	mention, err := w.postComment(ctx, comments, map[string]any{
		"body": mentionText, "mentions": []map[string]string{{"target": "session:" + target}},
	})
	if err != nil {
		return reads, fmt.Errorf("comment the mention on %s: %w", reads.Issue, err)
	}
	show(heldMentionStored, mention.CreatedAt, "comment "+mention.ID)
	if err := e.sleep(ctx, driveHeldMentionHold); err != nil {
		return reads, err
	}
	readMention := func() (dispatchComment, error) {
		var answer struct {
			Comment dispatchComment `json:"comment"`
		}
		raw, _, err := w.call(ctx, http.MethodGet, pair.base+"/api/v1/comments/"+url.PathEscape(mention.ID), nil)
		if err == nil {
			err = json.Unmarshal(raw, &answer)
		}
		return answer.Comment, err
	}
	if mention, err = readMention(); err != nil {
		return reads, fmt.Errorf("read the mention while its event is held: %w", err)
	}
	if state, _ := mention.outcome(); state == dispatchDeliveryPending {
		show(heldMentionWaiting, time.Now(), "delivery "+state)
	}
	restored = true
	if err := restore(ctx); err != nil {
		return reads, err
	}
	show(heldDeliveryReleased, time.Now(), heldReleasedDetail)
	received := func(text string) ([]DriveMessage, error) {
		stored, err := w.markedStored(ctx, before, text, func(subject string) bool { return onAgentSubject(subject, target) })
		if err != nil {
			return nil, err
		}
		seqs := map[uint64]bool{}
		for _, message := range stored {
			seqs[message.StreamSeq] = true
		}
		return w.receivedCopies(sessions, target, before, func(message StoredMessage) bool { return seqs[message.StreamSeq] }), nil
	}
	arrived := func() (bool, error) {
		if reads.HeldDelivery, err = received(eventText); err != nil {
			return false, err
		}
		if reads.StoredMention, err = received(mentionText); err != nil {
			return false, err
		}
		return len(reads.HeldDelivery) > 0 && len(reads.StoredMention) > 0, nil
	}
	for deadline := time.Now().Add(driveHeldRetryWait + e.bound()); ; {
		both, err := arrived()
		if err != nil {
			return reads, err
		}
		if both || !time.Now().Before(deadline) {
			break
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return reads, err
		}
	}
	if err := e.sleep(ctx, driveSecondCopyWait); err != nil {
		return reads, err
	}
	if _, err := arrived(); err != nil {
		return reads, err
	}
	if mention, err = readMention(); err != nil {
		return reads, fmt.Errorf("read the mention's delivery: %w", err)
	}
	for i := range reads.HeldDelivery {
		reads.HeldDelivery[i].Path = eventCopy
	}
	for i, copy := range reads.StoredMention {
		reads.StoredMention[i].Path = eventCopy
		if copy.EventID == mention.envelope() {
			reads.StoredMention[i].Path = mentionSend
		}
	}
	if copies := reads.HeldDelivery; len(copies) > 0 {
		if id := copies[0].EventID; id != "dispatch-"+reads.HeldEvent {
			return reads, fmt.Errorf("Dispatch logged a refused publish of event %s, and the held comment's event is %s", reads.HeldEvent, id)
		}
		show(heldEventReceived, copies[0].At, copies[0].EventID)
	}
	if copies := reads.StoredMention; len(copies) > 0 {
		show(heldMentionReceived, copies[0].At, copies[0].EventID)
	}
	if state, reason := mention.outcome(); state == dispatchDeliveryFailed {
		return reads, fmt.Errorf("Dispatch's own send of the mention failed: %s", reason)
	}
	return reads, nil
}

const heldReleasedDetail = "Dispatch's publish to the session is granted again"

func refusedDetail(refusal DriveLogLine) string {
	return "event " + refusal.Attrs["event_id"] + ": " + refusal.Attrs["error"]
}

func (w *loadWorkload) routedIssue(ctx context.Context, e *EventContext, base, title, session string, after uint64) (string, error) {
	write := func(method, address string, body map[string]any) (key string, lastSeq int, err error) {
		raw, _, err := w.call(ctx, method, address, body)
		if err != nil {
			return "", 0, err
		}
		var issue struct {
			Key     string `json:"key"`
			LastSeq int    `json:"last_seq"`
		}
		if err := json.Unmarshal(raw, &issue); err != nil {
			return "", 0, err
		}
		if issue.Key == "" {
			return "", 0, fmt.Errorf("the issue Dispatch answered names no key: %.200s", raw)
		}
		return issue.Key, issue.LastSeq, nil
	}
	key, _, err := write(http.MethodPost, base+"/api/v1/issues", map[string]any{
		"project": workloadProject, "title": title, "force": true, "spec": "# " + title + "\n\nThe first delivery of one of this issue's events is held.\n",
	})
	if err != nil {
		return "", fmt.Errorf("create the issue: %w", err)
	}
	_, routedAt, err := write(http.MethodPatch, base+"/api/v1/issues/"+url.PathEscape(key), map[string]any{"route": "session:" + session})
	if err != nil {
		return key, fmt.Errorf("route %s to %s: %w", key, session, err)
	}
	routed := fmt.Sprintf(`\"issue_key\":\"%s\"`, key)
	for deadline := time.Now().Add(e.bound()); ; {
		stored, err := w.markedStored(ctx, after, routed, func(subject string) bool { return onAgentSubject(subject, session) })
		if err != nil {
			return key, err
		}
		for _, message := range stored {
			if seq, err := w.dispatchEventSeq(ctx, message.StreamSeq); err != nil {
				return key, err
			} else if seq >= routedAt {
				return key, nil
			}
		}
		if !time.Now().Before(deadline) {
			return key, fmt.Errorf("%s's own subject holds no event %d of %s, its route, within %s", session, routedAt, key, e.bound())
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return key, err
		}
	}
}

func (w *loadWorkload) dispatchEventSeq(ctx context.Context, streamSeq uint64) (int, error) {
	raw, err := w.legacy.GetMsg(bus.Stream, streamSeq, nats.Context(ctx))
	if err != nil {
		return 0, fmt.Errorf("read stored message %d: %w", streamSeq, err)
	}
	var envelope listenerwire.Envelope
	var event struct {
		Seq int `json:"seq"`
	}
	if err := json.Unmarshal(raw.Data, &envelope); err != nil {
		return 0, fmt.Errorf("read stored message %d: %w", streamSeq, err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		return 0, fmt.Errorf("read the event of stored message %d: %w", streamSeq, err)
	}
	return event.Seq, nil
}

func (w *loadWorkload) refusePublish(ctx context.Context, e *EventContext, user string, subjects ...string) (restore func(context.Context) error, err error) {
	granted, ok := w.auth.clone().User(user)
	if !ok {
		return nil, fmt.Errorf("the authorization has no user %s", user)
	}
	next, err := DenyPublishSubjects(w.auth, user, subjects...)
	if err != nil {
		return nil, err
	}
	if err := w.applyAuth(ctx, e, next); err != nil {
		return nil, fmt.Errorf("refuse %s's publish to %v: %w", user, subjects, err)
	}
	return func(ctx context.Context) error {
		next := w.auth.clone()
		i := slices.IndexFunc(next.Users, func(u AuthUserSpec) bool { return u.Name == user })
		if i < 0 {
			return fmt.Errorf("the authorization has no user %s to grant its publishes again", user)
		}
		next.Users[i].Permissions = granted.Permissions
		if err := w.applyAuth(ctx, e, next); err != nil {
			return fmt.Errorf("grant %s's publish to %v again: %w", user, subjects, err)
		}
		return nil
	}, nil
}

const (
	dispatchDeliveryPending = "pending"
	dispatchDeliveryFailed  = "failed"
)

type dispatchComment struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	Deliveries []struct {
		State      string  `json:"state"`
		EnvelopeID *string `json:"envelope_id"`
		Error      *string `json:"error"`
	} `json:"deliveries"`
}

func (c dispatchComment) outcome() (state, reason string) {
	if len(c.Deliveries) == 0 {
		return "", ""
	}
	last := c.Deliveries[len(c.Deliveries)-1]
	return last.State, deref(last.Error)
}

func (c dispatchComment) envelope() string {
	if len(c.Deliveries) == 0 {
		return ""
	}
	return deref(c.Deliveries[len(c.Deliveries)-1].EnvelopeID)
}

func (w *loadWorkload) postComment(ctx context.Context, address string, body any) (dispatchComment, error) {
	var comment dispatchComment
	raw, _, err := w.call(ctx, http.MethodPost, address, body)
	if err != nil {
		return comment, err
	}
	if err := json.Unmarshal(raw, &comment); err != nil {
		return comment, fmt.Errorf("read the comment: %w", err)
	}
	if comment.ID == "" || comment.CreatedAt.IsZero() {
		return comment, fmt.Errorf("the comment Dispatch answered names no id or time: %.200s", raw)
	}
	return comment, nil
}

func (w *loadWorkload) roleLaneHooks(e *EventContext) RoleLaneDriveHooks {
	var granted AuthUserSpec
	grant := func(ctx context.Context, user AuthUserSpec) error {
		next := w.auth.clone()
		i := slices.IndexFunc(next.Users, func(u AuthUserSpec) bool { return u.Name == user.Name })
		if i < 0 {
			return fmt.Errorf("the authorization has no user %q", user.Name)
		}
		next.Users[i].Permissions = user.Permissions
		return w.applyAuth(ctx, e, next)
	}
	return RoleLaneDriveHooks{
		Take: func(ctx context.Context) error {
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
			taken := found
			taken.Permissions.Subscribe = slices.DeleteFunc(slices.Clone(found.Permissions.Subscribe), func(subject string) bool { return strings.HasPrefix(subject, contracts.RoleTopicPrefix) })
			if len(taken.Permissions.Subscribe) == len(found.Permissions.Subscribe) {
				return fmt.Errorf("user %s holds no subscription of the role lane to take", found.Name)
			}
			granted = found
			return grant(ctx, taken)
		},
		Restore: func(ctx context.Context) error { return grant(ctx, granted) },
	}
}

func (w *loadWorkload) driveMark(what string) string {
	return fmt.Sprintf("load-drive-%s-%s-%08d", harnessdrop.ControlMarker, what, w.readID.Add(1))
}

func lineNames(l DriveLogLine, mark string) bool {
	if strings.Contains(l.Msg, mark) {
		return true
	}
	for _, value := range l.Attrs {
		if strings.Contains(value, mark) {
			return true
		}
	}
	return false
}

const (
	inboxSubjects          = defaultInboxPrefix + ".>"
	duplicateInProcessCode = 10158
)

type publishWatch struct {
	conn      *nats.Conn
	messages  chan *nats.Msg
	publishes []InProcessPublish
	later     map[string]int
}

func (w *loadWorkload) watchPublishes(server WorkloadServer, publishes []InProcessPublish) (*publishWatch, error) {
	conn, err := nats.Connect(w.natsURL(server, HarnessAdminUser), nats.Name(HarnessAdminUser), nats.CustomInboxPrefix(harnessAdminInboxPrefix),
		nats.Timeout(driveRequestWait), nats.NoReconnect())
	if err != nil {
		return nil, fmt.Errorf("watch the publishes at %s: %w", server.Name, err)
	}
	watch := &publishWatch{conn: conn, messages: make(chan *nats.Msg, 1<<16), publishes: publishes, later: map[string]int{}}
	subjects := []string{inboxSubjects}
	for i := range publishes {
		publishes[i].Server = server.Name
		subjects = append(subjects, publishes[i].Subject)
	}
	for _, subject := range subjects {
		if _, err = conn.ChanSubscribe(subject, watch.messages); err != nil {
			break
		}
	}
	if err == nil {
		err = conn.FlushTimeout(driveRequestWait)
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("watch the publishes at %s: %w", server.Name, err)
	}
	return watch, nil
}

func (p *publishWatch) take(message *nats.Msg) {
	at := time.Now().UTC()
	if i := slices.IndexFunc(p.publishes, func(publish InProcessPublish) bool { return publish.Subject == message.Subject }); i >= 0 {
		switch id := message.Header.Get(nats.MsgIdHdr); {
		case p.publishes[i].SeenAt.IsZero():
			p.publishes[i].SeenAt, p.publishes[i].MessageID = at, id
		case id == p.publishes[i].MessageID:
			p.later[message.Reply] = i
		}
		return
	}
	i, ok := p.later[message.Subject]
	if !ok || !p.publishes[i].RefusedAt.IsZero() {
		return
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	if json.Unmarshal(message.Data, &answer) == nil && answer.Error != nil && answer.Error.ErrorCode == duplicateInProcessCode {
		p.publishes[i].RefusedAt, p.publishes[i].Refusal = at, answer.Error.Description
	}
}

func (p *publishWatch) await(ctx context.Context, within time.Duration, done func(InProcessPublish) bool) (missing []string, err error) {
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		missing = nil
		for _, publish := range p.publishes {
			if !done(publish) {
				missing = append(missing, publish.Request)
			}
		}
		if len(missing) == 0 {
			return nil, nil
		}
		select {
		case message := <-p.messages:
			p.take(message)
		case <-timer.C:
			return missing, nil
		case <-ctx.Done():
			return missing, ctx.Err()
		}
	}
}

func resendPublishes(mark string) []InProcessPublish {
	return []InProcessPublish{
		{Request: "team_publish", Subject: "notifications.team." + mark},
		{Request: "captured_publish", Subject: "notifications.load.drive.resend." + mark},
	}
}

func (w *loadWorkload) resendInProcess(ctx context.Context, e *EventContext) (reads ResendReads, err error) {
	replica, client, err := w.driveListener()
	if err != nil {
		return reads, err
	}
	mark := w.driveMark("resend")
	publishes := resendPublishes(mark)
	bodies := make([][]byte, len(publishes))
	for i, publish := range publishes {
		bodies[i], err = json.Marshal(listenerwire.PublishRequest{
			MessageBody: listenerwire.MessageBody{Source: "agent", Message: "resend_in_process " + publish.Request, IdempotencyKey: fmt.Sprintf("%s-%d", mark, i)},
			Topic:       publish.Subject,
		})
		if err != nil {
			return reads, err
		}
	}
	before, err := w.drainStream(ctx)
	if err != nil {
		return reads, err
	}
	freeze, err := w.freezeStream(ctx, e, replica, nil, nil)
	if err != nil {
		return reads, err
	}
	watch, err := w.watchPublishes(freeze.server, publishes)
	if err != nil {
		return reads, errors.Join(err, freeze.release(ctx))
	}
	defer watch.conn.Close()
	address := client.URL + "/v1/messages/publish"
	header := http.Header{listenerwire.ReadsHeader: {listenerwire.ReadsKeyTaken}}
	var sent []<-chan DriveAnswer
	send := func(suffix string) {
		for i := range bodies {
			request, topic := publishes[i].Request, publishes[i].Subject
			sent = append(sent, driveAsync(func() DriveAnswer {
				answer := w.driveRequest(ctx, request+suffix, http.MethodPost, address, header, bodies[i])
				answer.Subject = topic
				return answer
			}))
		}
	}
	send("")
	missing, err := watch.await(ctx, driveRequestWait, func(publish InProcessPublish) bool { return !publish.SeenAt.IsZero() })
	if err == nil && len(missing) > 0 {
		err = fmt.Errorf("the first %s did not reach %s within %s, so it was not resent", strings.Join(missing, " and "), freeze.server.Name, driveRequestWait)
	}
	if err == nil {
		clear(watch.later)
		send(driveResendSuffix)
		missing, err = watch.await(ctx, driveFreezeHold, func(publish InProcessPublish) bool { return !publish.RefusedAt.IsZero() })
		if err == nil && len(missing) > 0 {
			err = fmt.Errorf("the stream refused no resend of %s within %s: it found nothing in process", strings.Join(missing, " and "), driveFreezeHold)
		}
	}
	err = errors.Join(err, freeze.release(ctx))
	reads.InProcess = watch.publishes
	for _, answer := range sent {
		reads.Answers = append(reads.Answers, <-answer)
	}
	if err != nil {
		return reads, err
	}
	for deadline := time.Now().Add(e.bound()); ; {
		settled := true
		for i, answer := range reads.Answers {
			stored, err := w.markedStored(ctx, before, mark, func(subject string) bool { return subject == answer.Subject })
			if err != nil {
				return reads, err
			}
			reads.Answers[i].Stored = len(stored) == 1
			settled = settled && len(stored) > 0
		}
		if settled || !time.Now().Before(deadline) {
			return reads, nil
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return reads, err
		}
	}
}

func (w *loadWorkload) pauseConsumer(ctx context.Context, consumer string, d time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, driveRequestWait)
	defer cancel()
	until := time.Now().Add(d).UTC()
	reply, err := requestNATS(ctx, w.conn, "$JS.API.CONSUMER.PAUSE."+bus.Stream+"."+consumer, workloadRaw(map[string]string{"pause_until": until.Format(time.RFC3339Nano)}))
	if err != nil {
		return fmt.Errorf("pause %s: %w", consumer, err)
	}
	var paused struct {
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &paused); err != nil {
		return fmt.Errorf("pause %s: read the answer: %w", consumer, err)
	}
	if paused.Error != nil {
		return fmt.Errorf("pause %s: %s", consumer, paused.Error.Description)
	}
	for {
		reply, err := requestNATS(ctx, w.conn, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, nil)
		if err != nil {
			return fmt.Errorf("pause %s: read consumer info: %w", consumer, err)
		}
		var info consumerInfoReply
		if err := json.Unmarshal(reply.Data, &info); err != nil {
			return fmt.Errorf("pause %s: read consumer info answer: %w", consumer, err)
		}
		if info.Error != nil {
			return fmt.Errorf("pause %s: %w", consumer, info.Error)
		}
		if info.ConsumerInfo != nil && info.Config.PauseUntil != nil && info.Config.PauseUntil.Equal(until) &&
			(info.Paused || !time.Now().Before(until)) {
			return nil
		}
		if err := workloadSleep(ctx, drivePoll); err != nil {
			return fmt.Errorf("pause %s: %w", consumer, err)
		}
	}
}

func (w *loadWorkload) webhookReplayInProcess(ctx context.Context, e *EventContext) (reads InProcessReads, err error) {
	replica, client, err := w.driveListener()
	if err != nil {
		return reads, err
	}
	session := w.driveMark("exception")
	topic := "notifications.team." + session
	instance := session + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	registered := false
	defer func() {
		if registered {
			_, deleteErr := client.DeleteSession(context.WithoutCancel(ctx), session, instance)
			err = errors.Join(err, deleteErr)
		}
	}()
	durable := bus.ListenerDurable(replica.MachineID)
	exception := DriveAnswer{Request: "delivery_exception", Subject: bus.ExceptionTopicPrefix + topic}
	var before uint64
	freeze, err := w.freezeStream(ctx, e, replica, []string{durable}, func(ctx context.Context) error {
		var err error
		if before, err = w.drainStream(ctx); err != nil {
			return err
		}
		if err := w.pauseConsumer(ctx, durable, driveExceptionHold); err != nil {
			return err
		}
		envelope := listenerwire.Envelope{EventID: session, TraceID: session, Source: "agent", SourceEventID: session, Topic: topic, DedupeKey: session,
			IssuedAt: time.Now().UnixMilli(), PayloadSummary: "webhook_replay_in_process delivery exception", Payload: driveUnreadableMode}
		exception.At = time.Now().UTC()
		if err := w.publishStored(ctx, topic, workloadRaw(envelope)); err != nil {
			return fmt.Errorf("store the message whose delivery exception is made in process: %w", err)
		}
		if _, err := client.Subscribe(ctx, listenerwire.SubscribeRequest{
			SessionID: session, Dir: "/work/" + session, Title: "load " + session,
			Topics: []string{topic}, SelfSubscribed: true, Capabilities: []string{},
			Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: instance},
			ClientInstanceID: instance,
		}); err != nil {
			return fmt.Errorf("register %s on %s: %w", session, topic, err)
		}
		registered = true
		if err := e.sleep(ctx, driveRegistryWait); err != nil {
			return err
		}
		return w.pauseConsumer(ctx, durable, driveExceptionPause)
	})
	if err != nil {
		return reads, err
	}
	hook := ProfileWebhook{Route: "github", Event: "push"}
	at := time.Now().UTC()
	id := w.driveMark("webhook")
	raw, err := webhookPayload(hook, id, w.readID.Add(1), at)
	if err != nil {
		return reads, errors.Join(err, freeze.release(ctx))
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
	reads.Answers = []DriveAnswer{<-first}
	if replay != nil {
		reads.Answers = append(reads.Answers, *replay)
	}
	reads.Own = func(l DriveLogLine) bool {
		return lineNames(l, topic) || webhookPublishResult(l.Msg) != "" && (lineNames(l, id) || !strings.Contains(l.Msg, "delivery="))
	}
	if err != nil {
		return reads, err
	}
	for deadline := time.Now().Add(e.bound()); !exception.Stored; {
		stored, err := w.markedStored(ctx, before, topic, func(subject string) bool { return subject == exception.Subject })
		if err != nil {
			return reads, err
		}
		exception.Stored = len(stored) > 0
		if !time.Now().Before(deadline) {
			break
		}
		if err := e.sleep(ctx, drivePoll); err != nil {
			return reads, err
		}
	}
	reads.Answers = append(reads.Answers, exception)
	return reads, nil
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

var driverMoments = []DriverMoment{MomentServersServe, MomentFirstGenerationsReady, MomentPhaseStart, MomentProducersStopped, MomentBeforeEndStop, MomentProgramsStopped}

// DriverHook runs synchronously at one driver moment. Its error names the observer and moment in
// the run's failure. Normal moments stop at the first failure; MomentProgramsStopped instead lets
// every hook release its resources before the shared observer connection closes.
// A hook may keep v and use it from goroutines of its own until the run ends.
type DriverHook func(ctx context.Context, v *DriverView) error

// LoadDriver is the handle a load run's observers take on its driver (ObserverContext.Driver). An
// observer registers its hooks in Prepare (On); at each moment the run reaches, the driver runs them
// with a view of the run (DriverView). Apart from the settle the run makes anyway, the driver-held
// parts of the reader cases (DriverView.ReaderCases) and a listener NATS interposition
// (InterposeListenerNATS), nothing it gives changes the run's offered load, its events or its
// faults. A run whose observers are core alone runs no hook.
type LoadDriver struct {
	watched     bool
	readerCases bool
	variant     string
	settled     chan struct{}
	settle      DriverSettle
	ended       chan struct{}

	mu           sync.Mutex
	preparing    string
	refusals     []error
	late         []error
	hooks        []driverHook
	interposer   ListenerNATSInterposer
	interposedBy string
}

type driverHook struct {
	observer string
	moment   DriverMoment
	hook     DriverHook
}

func newLoadDriver(eff *EffectiveRun) *LoadDriver {
	return &LoadDriver{
		watched:     eff.watched(),
		readerCases: readerCaseRun(eff.Run.Checks),
		variant:     eff.Run.Variant,
		settled:     make(chan struct{}),
		ended:       make(chan struct{}),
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

func (d *LoadDriver) interposition() (string, ListenerNATSInterposer) {
	if d == nil {
		return "", nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.interposedBy, d.interposer
}

func (d *LoadDriver) prepare(observer string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.preparing, d.refusals = observer, nil
}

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

func (d *LoadDriver) observed() bool {
	return d != nil && d.watched
}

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

func (d *LoadDriver) takeLate() error {
	err := errors.Join(d.late...)
	d.late = nil
	if err != nil {
		return fmt.Errorf("load workload: %w", err)
	}
	return nil
}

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

func (w *loadWorkload) driver() *LoadDriver {
	if w.oc == nil {
		return nil
	}
	return w.oc.Driver
}

type driverHooksRecord struct {
	Moment    DriverMoment    `json:"moment"`
	Phase     *string         `json:"phase"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
	Hooks     []driverHookRun `json:"hooks"`
}

type driverHookRun struct {
	Observer  string    `json:"observer"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Error     *string   `json:"error"`
}

func (w *loadWorkload) moment(ctx context.Context, m DriverMoment, phase string) error {
	record, err := w.runDriverHooks(ctx, m, phase)
	if record == nil {
		return err
	}
	return errors.Join(err, w.emit(ctx, "driver_hooks", record))
}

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
	ctx = withRunDeadline(ctx)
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
	Moment DriverMoment
	Phase  string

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

// DriverSettle is the settle side A runs after the last phase (README "Finalization", step 1): the
// phase and step it closed; when its producers, the step's schedule, stopped; the fence, the
// stream's last sequence the settle read to; when its deliveries settled, within the run's settle
// bound; the live work then, the step's deliveries from storage to receipt, each outstanding one
// (a delivery with no receipt whose recipient is not intentionally absent) and the intentionally
// absent sessions, whose deliveries it keeps apart; and its consumer read, as its consumers line
// holds it.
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
}

func (s DriverSettle) clone() DriverSettle {
	s.Outstanding, s.Absent, s.Consumers = slices.Clone(s.Outstanding), slices.Clone(s.Absent), bytes.Clone(s.Consumers)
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
	return sessions.PauseRegistrations(), nil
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

func (w *loadWorkload) publishSettle() {
	d := w.driver()
	if !d.observed() {
		return
	}
	select {
	case <-d.settled:
	default:
		d.settle = w.stepSettle
		close(d.settled)
	}
}

// DriverRecord is the run's record so far, each part a copy. Frames and Registrations are the
// frames the run's sessions read, each with its answer, and the registrations they sent, since the
// current step began; each earlier step's are in its entry of Phases (recipient_transcripts and
// registration_transcripts). Arrivals is each relay frame the sessions' own subscriptions received
// since the run's first step began, before an answer policy or an absent session's drop
// (ListenerSessions.Arrivals); connection probes are not frames. LiveSessions is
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
	w.recordMu.Lock()
	programs, phases, consumerReads := workloadRaw(w.programs), slices.Clone(w.phases), workloadRaw(w.consumerReads)
	events, faults, drives := maps.Clone(w.events), maps.Clone(w.faults), maps.Clone(w.drives)
	rec.LastConsumerRead = bytes.Clone(w.lastConsumers)
	rec.RoleSends = append([]DriverRoleSend{}, w.roleSends...)
	w.recordMu.Unlock()
	rec.Programs, rec.Processes, rec.Phases, rec.ConsumerReads = programs, workloadRaw(processes), workloadRaw(phases), consumerReads
	rec.Events, rec.Faults, rec.Drives = workloadRaw(events), workloadRaw(faults), workloadRaw(drives)
	if w.evaluator != nil {
		evaluator := w.evaluator.engine.Record()
		rec.Evaluator = workloadRaw(evaluator)
		for _, read := range evaluator.MetricsAtStart {
			if read.Body == nil || !slices.ContainsFunc(w.oc.Run.Builds, func(b BuildSpec) bool { return b.Program == read.Program && b.Drive == "" && b.Baseline }) {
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
// its request took, publish for a publish to the role's topic (notifications.role.<role>), the one
// route by which the run sends to a role; its caller class, shared_token for the run's bearer, and
// its caller, the source session the request names, "" where it names none; the listener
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

var offeredLabelNames = [][2]string{
	{"envoy_messages_received_total", "source"}, {"envoy_messages_received_total", "topic_prefix"},
	{"envoy_listener_requests_total", "path"},
	{"envoy_webhook_body_refused_total", "path"},
	{"envoy_listener_start_time_seconds", "machine"},
}

type stepLabels struct {
	mu       sync.Mutex
	open     bool
	values   map[[2]string]map[string]bool
	machines map[string]string
}

func newStepLabels() *stepLabels {
	return &stepLabels{values: map[[2]string]map[string]bool{}, machines: map[string]string{}}
}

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

func (l *stepLabels) started(instance, machine string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.machines[instance] = machine
	l.addLocked("envoy_listener_start_time_seconds", "machine", machine)
}

func (l *stepLabels) add(metric, label, value string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addLocked(metric, label, value)
}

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

func (w *loadWorkload) noteCall(req *http.Request) {
	if req.Context().Value(calledKey{}) == nil {
		return
	}
	for _, program := range w.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			if generation.Address == req.URL.Host {
				calls(req.Context(), program.Program, generation.InstanceID)
			}
		}
	}
}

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
	case path == "/webhook/github" || path == "/webhook/slack":
		w.labels.add("envoy_webhook_body_refused_total", "path", path)
		return -1
	case path != "/v1" && !strings.HasPrefix(path, "/v1/"):
		return -1
	}
	_, route := listenerRoutes.Handler(req)
	w.labels.add("envoy_listener_requests_total", "path", route)
	if req.Method != http.MethodPost || route != "/v1/messages/publish" {
		return -1
	}
	var body struct {
		Topic         string `json:"topic"`
		SourceSession string `json:"source_session"`
	}
	if json.Unmarshal(requestBody(req), &body) != nil {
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

var readerCaseClauses = []string{"traffic.binding-gauges", "traffic.binding-freshness"}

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

// ReaderCaseDriver is the parts of the binding freshness reader cases that act on the running
// driver. Each acts on the run: a case calls them from a hook at MomentProducersStopped or
// MomentBeforeEndStop, or after Profile returns, while the run's goroutine waits for it.
type ReaderCaseDriver struct {
	Replicas        ReplicaController
	NextInstance    func(replica ReplicaProcess) string
	Register        func(ctx context.Context, instance, sessionID string, selfSubscribed bool, topics []string) error
	ClaimRole       func(ctx context.Context, instance, sessionID, role string) error
	Profile         func(ctx context.Context) error
	DeliverRole     func(ctx context.Context, instance, role string) error
	RecreateDurable func(ctx context.Context, machineID string) error
}

// ReaderCases is the driver-held parts of the reader cases, given only in a run whose check's
// manifest names a reader case (readerCaseClauses), and nil in every other run.
func (v *DriverView) ReaderCases() *ReaderCaseDriver {
	w := v.w
	if d := w.driver(); d == nil || !d.readerCases {
		return nil
	}
	return &ReaderCaseDriver{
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
}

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

func (r readerCaseReplicas) SampleProcesses(ctx context.Context) error {
	return r.replicas().SampleProcesses(ctx)
}

func (r readerCaseReplicas) SIGKILL(ctx context.Context, replica ReplicaProcess) error {
	if err := r.SampleProcesses(ctx); err != nil {
		return err
	}
	return r.replicas().SIGKILL(ctx, replica)
}

func (r readerCaseReplicas) SIGTERM(ctx context.Context, replica ReplicaProcess) error {
	if err := r.SampleProcesses(ctx); err != nil {
		return err
	}
	return r.replicas().SIGTERM(ctx, replica)
}

func (r readerCaseReplicas) Wait(ctx context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
	return r.replicas().Wait(ctx, replica)
}

func (r readerCaseReplicas) AssignedSessions(ctx context.Context, replica ReplicaProcess) ([]string, error) {
	return r.replicas().AssignedSessions(ctx, replica)
}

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

func (w *loadWorkload) listenerClient(instance string) (*listenerclient.Client, error) {
	program, _, ok := w.generationOf(instance)
	client := w.clients[instance]
	if !ok || program.Program != programListener || client == nil {
		return nil, fmt.Errorf("reader case: %s is no listener generation the run started", instance)
	}
	return client, nil
}

func (w *loadWorkload) deliverRole(ctx context.Context, instance, role string) error {
	client, err := w.listenerClient(instance)
	if err != nil {
		return err
	}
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
	marker := fmt.Sprintf("deliver_role %s (%s) seed %d at %d", role, harnessdrop.ControlMarker, w.oc.Run.Run.Seed, time.Now().UnixNano())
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
				return f.SessionID == holder && f.StreamSeq == m.StreamSeq && f.ListenerInstance == instance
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

func deref[T any](p *T) (value T) {
	if p != nil {
		value = *p
	}
	return value
}
