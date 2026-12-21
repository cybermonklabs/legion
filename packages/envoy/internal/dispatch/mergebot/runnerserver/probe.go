package runnerserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// The states of a probe, as /v1/health names them: queued, the service holds the action and no
// worker has taken it; executing, a worker runs it; executed, it ran and exited 0; and the faults:
// refused (no worker serves the set), failed (it ran and did not exit 0, or the service answered it
// with another fault), auth_failed and unreachable. A run's probe has one more state, unavailable:
// the service answered UNAVAILABLE, as a scheduler does in its first seconds, and the probe asks
// again; the health's probe asks once, so it names that answer unreachable.
const (
	probeQueued      = "queued"
	probeExecuting   = "executing"
	probeExecuted    = "executed"
	probeRefused     = "refused"
	probeFailed      = "failed"
	probeAuthFailed  = "auth_failed"
	probeUnreachable = "unreachable"
	probeUnavailable = "unavailable"
)

// probePriority is the REAPI priority of every probe. A smaller value runs sooner, and the run's
// own actions run at Bazel's default, 0, so a pool takes the probe before the run's queued work: a
// probe that stays queued says no worker takes work, not that the run's own work fills the pool.
const probePriority = -100

// firstRetry is the wait before a run's probe asks again a service it did not reach; each later
// wait is twice the one before.
const firstRetry = 250 * time.Millisecond

// signal says a probe's state shows that the service runs work: a worker took the action, or it
// completed with exit 0, which a service that reports no EXECUTING stage gives alone.
func signal(state string) bool { return state == probeExecuting || state == probeExecuted }

// unreachable says a probe's state shows no service that answers it.
func unreachable(state string) bool { return state == probeUnreachable || state == probeUnavailable }

// notStarted is the reason of a run that no executor started, with its detail.
func notStarted(detail string) string { return runner.ReasonNoExecutorStarted + ":" + detail }

// startFault is the reason a probe's state of set gives a run that has not started, "" for none.
// A service that answers UNAVAILABLE is asked again until the detection bound, so it gives none.
func startFault(state, set string) string {
	switch state {
	case probeRefused:
		return notStarted(runner.ExecutorRefused + ":" + set)
	case probeFailed:
		return notStarted(runner.ExecutorFailed + ":" + set)
	case probeAuthFailed:
		return notStarted(runner.AuthFailed)
	case probeUnreachable:
		return notStarted(runner.ExecutorUnreachable)
	}
	return ""
}

// endpoint is the executor service the operator's file names and the cache its uploads go to, read
// as Bazel reads them for the run's `bazel test --config=remote`, with the instance, the TLS
// options and the headers of each kind of call.
type endpoint struct {
	executor service
	// cache is the service --remote_cache names, the executor where it names none.
	cache    service
	instance string
	ca       string
	cert     string
	key      string
	// headers go on every call, execHeaders on the execution calls alone and cacheHeaders on the
	// cache calls alone, as Bazel sends --remote_header, --remote_exec_header and
	// --remote_cache_header.
	headers      map[string]string
	execHeaders  map[string]string
	cacheHeaders map[string]string
}

// service is one gRPC service of the operator's file: its address, whether the operator names it
// with grpc://, which carries no TLS, and the credential helper that serves its host.
type service struct {
	target string
	host   string
	plain  bool
	helper string
}

// rcSections are the sections of the operator's file that Bazel reads for the run's `bazel test
// --config=remote`, in the order it applies them, a later value over an earlier: the lines of
// common, build and test, as test inherits from build and build from common, then the lines that
// --config=remote expands, since the command line names it after every rc file's plain lines.
var rcSections = []string{"common", "build", "test", "common:remote", "build:remote", "test:remote"}

// readEndpoint reads the operator's file at path.
func readEndpoint(path string) (endpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return endpoint{}, err
	}
	sections := map[string][][]string{}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) > 1 {
			sections[fields[0]] = append(sections[fields[0]], fields[1:])
		}
	}
	e := endpoint{headers: map[string]string{}, execHeaders: map[string]string{}, cacheHeaders: map[string]string{}}
	var executor, cache string
	helpers := map[string]string{}
	for _, section := range rcSections {
		for _, options := range sections[section] {
			for i := 0; i < len(options); i++ {
				// Bazel reads an option's value after `=`, or as the next word after a space.
				name, value, inline := strings.Cut(options[i], "=")
				if !inline && i+1 < len(options) && !strings.HasPrefix(options[i+1], "-") {
					i++
					value = options[i]
				}
				switch name {
				case "--remote_executor":
					executor = value
				case "--remote_cache":
					cache = value
				case "--remote_instance_name":
					e.instance = value
				case "--tls_certificate":
					e.ca = value
				case "--tls_client_certificate":
					e.cert = value
				case "--tls_client_key":
					e.key = value
				case "--remote_header":
					addHeader(e.headers, value)
				case "--remote_exec_header":
					addHeader(e.execHeaders, value)
				case "--remote_cache_header":
					addHeader(e.cacheHeaders, value)
				case "--credential_helper":
					if scope, helper, ok := strings.Cut(value, "="); ok {
						helpers[scope] = helper
					} else {
						helpers[""] = value
					}
				}
			}
		}
	}
	if executor == "" {
		return endpoint{}, errors.New("the operator's file names no --remote_executor")
	}
	if e.executor, err = grpcService("executor", executor, helpers); err != nil {
		return endpoint{}, err
	}
	e.cache = e.executor
	if cache != "" {
		if e.cache, err = grpcService("cache", cache, helpers); err != nil {
			return endpoint{}, err
		}
	}
	return e, nil
}

// addHeader adds a name=value header of the operator's file to headers.
func addHeader(headers map[string]string, header string) {
	if name, value, ok := strings.Cut(header, "="); ok {
		headers[strings.ToLower(name)] = value
	}
}

// grpcService reads the address of the operator's file that names its executor or its cache (kind),
// grpcs:// where it names no scheme, as Bazel reads it, with the credential helper of helpers that
// serves its host.
func grpcService(kind, address string, helpers map[string]string) (service, error) {
	if !strings.Contains(address, "://") {
		address = "grpcs://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "grpc" && u.Scheme != "grpcs") {
		return service{}, fmt.Errorf("the operator's file names the %s %q, which is no grpc:// or grpcs:// address", kind, address)
	}
	s := service{target: u.Host, host: u.Hostname(), plain: u.Scheme == "grpc"}
	// The most specific scope that holds the host, as Bazel picks a credential helper: the host
	// itself, then the longest *.<domain> above it, then the helper with no scope.
	best := -1
	for scope, helper := range helpers {
		rank := -1
		switch {
		case scope == s.host:
			rank = 1 << 20
		case strings.HasPrefix(scope, "*.") && strings.HasSuffix(s.host, scope[1:]):
			rank = len(scope)
		case scope == "":
			rank = 0
		}
		if rank > best {
			best, s.helper = rank, helper
		}
	}
	return s, nil
}

// dial connects to s with the file's TLS options and the credentials of every call to it.
func (e endpoint) dial(s service) (*grpc.ClientConn, error) {
	options := []grpc.DialOption{grpc.WithPerRPCCredentials(callCredentials{service: s, headers: e.headers})}
	if s.plain {
		options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		config := &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}
		if e.ca != "" {
			pem, err := os.ReadFile(e.ca)
			if err != nil {
				return nil, err
			}
			config.RootCAs = x509.NewCertPool()
			if !config.RootCAs.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("--tls_certificate %s holds no PEM certificate", e.ca)
			}
		}
		if e.cert != "" || e.key != "" {
			pair, err := tls.LoadX509KeyPair(e.cert, e.key)
			if err != nil {
				return nil, err
			}
			config.Certificates = []tls.Certificate{pair}
		}
		options = append(options, grpc.WithTransportCredentials(credentials.NewTLS(config)))
	}
	return grpc.NewClient(s.target, options...)
}

// callCredentials are the headers of every call to a service: the file's --remote_header values,
// then the headers the service's credential helper gives, by Bazel's credential helper protocol.
type callCredentials struct {
	service
	headers map[string]string
}

func (c callCredentials) GetRequestMetadata(ctx context.Context, uri ...string) (map[string]string, error) {
	headers := maps.Clone(c.headers)
	if c.helper == "" {
		return headers, nil
	}
	request, err := json.Marshal(map[string]string{"uri": "https://" + c.target})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, c.helper, "get")
	cmd.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Through children, as each command the runner waits for, so a run's end reaps no exit of it.
	if err := children.run(cmd); err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "the credential helper %s failed: %v: %s", c.helper, err, tail(stderr.Bytes()))
	}
	var answer struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "the credential helper %s printed no headers: %v", c.helper, err)
	}
	for name, values := range answer.Headers {
		headers[strings.ToLower(name)] = strings.Join(values, ",")
	}
	return headers, nil
}

// RequireTransportSecurity holds the credentials to TLS, but to a service the operator names with
// grpc://.
func (c callCredentials) RequireTransportSecurity() bool { return !c.plain }

// withHeaders is ctx with headers on its calls, beside the headers of every call.
func withHeaders(ctx context.Context, headers map[string]string) context.Context {
	pairs := make([]string, 0, 2*len(headers))
	for name, value := range headers {
		pairs = append(pairs, name, value)
	}
	return metadata.AppendToOutgoingContext(ctx, pairs...)
}

// probeSet is one property set the run owes: its properties with arch, and its name, each
// key=value in key order, as a reason and the health name it.
type probeSet struct {
	name       string
	properties map[string]string
}

// owedSets are the property sets of the checkout's bazel/remote/property-sets.json on arch: the
// (architecture, set) pairs the group route's tests ask for, which an operator serves each with a
// pool. A tree that holds no list owes the architecture's default set alone.
func owedSets(checkout, arch string) ([]probeSet, error) {
	var listed []map[string]string
	data, err := os.ReadFile(filepath.Join(checkout, "bazel", "remote", "property-sets.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		listed = []map[string]string{{"arch": arch}}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &listed); err != nil {
			return nil, fmt.Errorf("bazel/remote/property-sets.json: %w", err)
		}
	}
	var sets []probeSet
	for _, properties := range listed {
		if properties["arch"] != arch {
			continue
		}
		var parts []string
		for _, key := range slices.Sorted(maps.Keys(properties)) {
			parts = append(parts, key+"="+properties[key])
		}
		sets = append(sets, probeSet{name: strings.Join(parts, ","), properties: properties})
	}
	if len(sets) == 0 {
		return nil, fmt.Errorf("bazel/remote/property-sets.json lists no set of %s", arch)
	}
	return sets, nil
}

// probe sends one small action of set to the executor, /bin/true on the set's platform, which no
// cache may answer, and reports each state the service shows of it until it ends, or until ctx
// does. It ends on executed and on a fault. A channel that does not connect is unreachable, and a
// service that answers UNAVAILABLE is too, where retry does not hold, as for the health, which
// reports what it sees at once. Where retry holds, the probe asks again after firstRetry, then
// after twice the wait before; it is unavailable meanwhile where the service answered UNAVAILABLE,
// as a scheduler does in its first seconds.
func (e endpoint) probe(ctx context.Context, set probeSet, nonce string, retry bool, report func(state, detail string)) {
	executor, err := e.dial(e.executor)
	if err != nil {
		report(probeUnreachable, err.Error())
		return
	}
	defer executor.Close()
	cache := executor
	if e.cache != e.executor {
		if cache, err = e.dial(e.cache); err != nil {
			report(probeUnreachable, err.Error())
			return
		}
		defer cache.Close()
	}
	for wait := firstRetry; ; wait *= 2 {
		state, detail := probeUnreachable, ""
		switch {
		case !connected(ctx, executor):
			detail = "no connection to the service at " + e.executor.target
		case !connected(ctx, cache):
			detail = "no connection to the cache at " + e.cache.target
		default:
			state, detail = e.execute(ctx, cache, executor, set, nonce, report)
			if retry && state == probeUnreachable {
				state = probeUnavailable
			}
		}
		if ctx.Err() != nil {
			return
		}
		report(state, detail)
		if !retry || !unreachable(state) {
			return
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// connected says conn reaches the service now: a channel whose connection fails reaches none.
func connected(ctx context.Context, conn *grpc.ClientConn) bool {
	conn.Connect()
	for {
		switch state := conn.GetState(); state {
		case connectivity.Ready:
			return true
		case connectivity.TransientFailure, connectivity.Shutdown:
			return false
		default:
			if !conn.WaitForStateChange(ctx, state) {
				return false
			}
		}
	}
}

// execute uploads the probe's action to the cache and asks the executor to run it, reporting each
// stage the service shows before its end, and answers that end: the probe's state and its detail,
// or no state where ctx ended first. A stream that breaks after the service named the operation is
// resumed with WaitExecution on that name, as Bazel resumes it, and the probe keeps the state it
// showed; a break before the service named one, or before a resumed stream answered, is its end.
func (e endpoint) execute(ctx context.Context, cache, executor *grpc.ClientConn, set probeSet, nonce string, report func(state, detail string)) (string, string) {
	platform := &repb.Platform{}
	properties := maps.Clone(set.properties)
	properties["OSFamily"] = "linux"
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		platform.Properties = append(platform.Properties, &repb.Platform_Property{Name: name, Value: properties[name]})
	}
	command := &repb.Command{
		Arguments:            []string{"/bin/true"},
		EnvironmentVariables: []*repb.Command_EnvironmentVariable{{Name: "MERGE_BOT_RUNNER_PROBE", Value: nonce}},
		Platform:             platform,
	}
	commandBlob, commandDigest := blob(command)
	_, rootDigest := blob(&repb.Directory{})
	action := &repb.Action{CommandDigest: commandDigest, InputRootDigest: rootDigest, DoNotCache: true, Platform: platform}
	actionBlob, actionDigest := blob(action)
	cas := repb.NewContentAddressableStorageClient(cache)
	uploaded, err := cas.BatchUpdateBlobs(withHeaders(ctx, e.cacheHeaders), &repb.BatchUpdateBlobsRequest{InstanceName: e.instance, Requests: []*repb.BatchUpdateBlobsRequest_Request{
		{Digest: commandDigest, Data: commandBlob}, {Digest: actionDigest, Data: actionBlob},
	}})
	if err != nil {
		return answered(ctx, stateOf(err), "the upload of the probe: "+err.Error())
	}
	for _, response := range uploaded.GetResponses() {
		if code := codes.Code(response.GetStatus().GetCode()); code != codes.OK {
			return stateOfCode(code), "the upload of the probe: " + response.GetStatus().GetMessage()
		}
	}
	execution, calls := repb.NewExecutionClient(executor), withHeaders(ctx, e.execHeaders)
	stream, err := execution.Execute(calls, &repb.ExecuteRequest{
		InstanceName: e.instance, ActionDigest: actionDigest, SkipCacheLookup: true,
		ExecutionPolicy: &repb.ExecutionPolicy{Priority: probePriority},
	})
	// name is the operation the service named; resumed says the stream waits on it and has not
	// answered yet.
	name, resumed := "", false
	for err == nil {
		operation, broke := stream.Recv()
		if broke != nil {
			err = broke
			if name != "" && !resumed && broken(err) && ctx.Err() == nil {
				resumed = true
				stream, err = execution.WaitExecution(calls, &repb.WaitExecutionRequest{Name: name})
			}
			continue
		}
		resumed = false
		if operation.GetName() != "" {
			name = operation.GetName()
		}
		var progress repb.ExecuteOperationMetadata
		if operation.GetMetadata().UnmarshalTo(&progress) == nil && progress.GetStage() == repb.ExecutionStage_EXECUTING {
			report(probeExecuting, "")
		} else if !operation.GetDone() {
			report(probeQueued, "")
		}
		if !operation.GetDone() {
			continue
		}
		if failure := operation.GetError(); failure != nil {
			return stateOfCode(codes.Code(failure.GetCode())), failure.GetMessage()
		}
		var response repb.ExecuteResponse
		if err := operation.GetResponse().UnmarshalTo(&response); err != nil {
			return probeFailed, "the probe's answer is no ExecuteResponse: " + err.Error()
		}
		if code := codes.Code(response.GetStatus().GetCode()); code != codes.OK {
			return stateOfCode(code), response.GetStatus().GetMessage()
		}
		if exit := response.GetResult().GetExitCode(); exit != 0 {
			return probeFailed, fmt.Sprintf("/bin/true exited %d on the set's worker", exit)
		}
		return probeExecuted, ""
	}
	if errors.Is(err, io.EOF) {
		return probeFailed, "the service ended the probe's stream before the probe completed"
	}
	return answered(ctx, stateOf(err), err.Error())
}

// broken says a probe's stream ended with no answer of the service's: it broke, INTERNAL,
// CANCELLED or UNAVAILABLE, or it ended before the operation was done.
func broken(err error) bool {
	switch status.Code(err) {
	case codes.Internal, codes.Canceled, codes.Unavailable:
		return true
	}
	return errors.Is(err, io.EOF)
}

// answered is a probe's end on a call's error: none where ctx ended, since the call then ended
// with the probe's cancel, not with the service's answer.
func answered(ctx context.Context, state, detail string) (string, string) {
	if ctx.Err() != nil {
		return "", ""
	}
	return state, detail
}

// blob is a message's bytes and its SHA-256 digest.
func blob(m proto.Message) ([]byte, *repb.Digest) {
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return data, &repb.Digest{Hash: hex.EncodeToString(sum[:]), SizeBytes: int64(len(data))}
}

func stateOf(err error) string { return stateOfCode(status.Code(err)) }

// stateOfCode is the probe's state for a gRPC code the service answered: a set no worker serves
// is FAILED_PRECONDITION, as REAPI's Execute says.
func stateOfCode(code codes.Code) string {
	switch code {
	case codes.FailedPrecondition:
		return probeRefused
	case codes.Unauthenticated, codes.PermissionDenied:
		return probeAuthFailed
	case codes.Unavailable:
		return probeUnreachable
	}
	return probeFailed
}

// noExecutor is the cause with which the start signal stops a run: reason is the run's whole
// reason (no_executor_started:<detail>, executor_stopped, history_stalled or runner_setup:inotify),
// and detail what the history step, the probes and the build events showed.
type noExecutor struct{ reason, detail string }

func (e *noExecutor) Error() string { return e.reason + ": " + e.detail }

// startSignal is what the watch of a run's start signal shows: each set's latest probe, whether the
// run has started, and how many detection bounds passed after the start with no progress.
type startSignal struct {
	sets    []probeSet
	mu      sync.Mutex
	states  map[string]string
	details map[string]string
	started bool
	quiet   int
	// bazel is closed once the run's first Bazel command starts.
	bazel     chan struct{}
	bazelOnce sync.Once
	// done is closed when the watch ends.
	done chan struct{}
}

// newStartSignal is the start signal of a run before its history step.
func newStartSignal() *startSignal {
	return &startSignal{states: map[string]string{}, details: map[string]string{}, bazel: make(chan struct{}), done: make(chan struct{})}
}

// bazelStarts tells the watch that a Bazel command of the run starts; the first arms the detection
// bound, and a later one changes nothing. A pass that watches no start signal (nil) tells none.
func (w *startSignal) bazelStarts() {
	if w != nil {
		w.bazelOnce.Do(func() { close(w.bazel) })
	}
}

// boundedHistory runs the run's history step within the detection bound counted from the run's
// request, and answers the step's answer. A history step (its fetch, its base script and its
// files) still running when the bound passes stops the run, unavailable: history_stalled, since
// the bound that waits for the executor counts only from the run's first Bazel command.
func (p *pass) boundedHistory(ctx context.Context) bool {
	at := p.requestedAt.Add(p.r.s.DetectBound)
	ended := make(chan bool, 1)
	go func() { ended <- p.history(ctx) }()
	select {
	case ok := <-ended:
		return ok
	case <-p.r.detectBound(at, p.signal):
	}
	// A step that ended as the bound passed held nothing.
	select {
	case ok := <-ended:
		return ok
	default:
	}
	p.stopRun(&noExecutor{runner.ReasonHistoryStalled, fmt.Sprintf("the history step (the checkout's fetch, its base script and its history's files) was still running at %s, %s after the run's request",
		at.UTC().Format(time.RFC3339), p.r.s.DetectBound)})
	<-ended
	return false
}

// signalWatch follows a run's start signal, from one goroutine. Until the run starts, a probe of
// each set the run owes: a probe's fault stops the run at once, and the run starts once its build
// events show progress (a test result the executor or a cache gave) or every set's probe completed.
// At the detection bound, counted from the start of the run's first Bazel command, a run whose
// every set's probe started or completed starts, and any other is stalled; a probe that started is
// not cancelled before that, since it can still fail on its worker. After the start, Bazel's build
// events name no action still running, so a busy pool and a lost one look alike: each time no
// progress shows for the detection bound, each set with no probe in flight is probed again, and a
// probe the service refuses or fails, or one that reaches no service through a whole bound, stops
// the run, executor_stopped. A probe that stays queued stops nothing.
type signalWatch struct {
	p       *pass
	e       endpoint
	w       *startSignal
	events  *buildEvents
	reports chan probeReport
	// cancelStart ends the start's probes.
	cancelStart context.CancelFunc
	started     bool
	bound       <-chan time.Time
	// round counts the bounds that sent probes after the start; rounds is each set's latest
	// probe's round, and inFlight says that probe has not ended.
	round    int
	rounds   map[string]int
	inFlight map[string]bool
	// answered says a set's probe reached the service since the last bound passed.
	answered map[string]bool
}

// probeReport is a state a probe of set showed, or its end; round 0 is the start's probes.
type probeReport struct {
	set           string
	round         int
	state, detail string
	ended         bool
}

// watchStart starts the watch of p's run on its start signal, p.signal, and ends that signal's
// watch where it cannot. stop cancels the run with its cause; the watch ends when ctx does.
func (p *pass) watchStart(ctx context.Context, stop context.CancelCauseFunc) {
	fail := func(cause *noExecutor) {
		stop(cause)
		close(p.signal.done)
	}
	e, err := readEndpoint(p.r.s.Bazelrc)
	if err != nil {
		fail(&noExecutor{notStarted(runner.ExecutorUnreachable), err.Error()})
		return
	}
	sets, err := owedSets(p.checkout.dir, p.r.s.Arch)
	if err != nil {
		fail(&noExecutor{notStarted(runner.ExecutorRefused + ":arch=" + p.r.s.Arch), err.Error()})
		return
	}
	// The build event files of the run's Bazel commands, followed by the kernel's notice of each
	// write (inotify), not read on a clock.
	watch, grew, err := watchBuildEvents(p.temp)
	if err != nil {
		fail(&noExecutor{runner.ReasonRunnerSetup + ":inotify", "the run's build events cannot be watched: " + err.Error()})
		return
	}
	p.signal.sets = sets
	s := &signalWatch{
		p: p, e: e, w: p.signal, events: &buildEvents{offsets: map[string]int64{}}, reports: make(chan probeReport),
		rounds: map[string]int{}, inFlight: map[string]bool{}, answered: map[string]bool{},
	}
	start, cancelStart := context.WithCancel(ctx)
	s.cancelStart = cancelStart
	for _, set := range sets {
		s.send(start, set)
	}
	go func() {
		defer close(s.w.done)
		defer cancelStart()
		defer watch.Close()
		bazel := s.w.bazel
		if s.events.progress(p.temp) {
			s.begin()
		}
		for {
			var cause *noExecutor
			select {
			case <-ctx.Done():
				return
			case <-bazel:
				bazel = nil
				s.arm()
			case report := <-s.reports:
				cause = s.take(report)
			case <-grew:
				s.progress()
			case <-s.bound:
				cause = s.passed(ctx)
			}
			if cause != nil {
				stop(cause)
				return
			}
		}
	}()
}

// clockBound passes a run's detection bound at at, on the clock.
func clockBound(at time.Time, _ *startSignal) <-chan time.Time { return time.After(time.Until(at)) }

// send starts a probe of set in the current round, whose reports reach the watch until it ends.
func (s *signalWatch) send(ctx context.Context, set probeSet) {
	round := s.round
	s.rounds[set.name], s.inFlight[set.name] = round, true
	s.w.forget(set.name)
	report := func(r probeReport) {
		select {
		case s.reports <- r:
		case <-s.w.done:
		}
	}
	go func() {
		s.e.probe(ctx, set, fmt.Sprintf("%s/%d", s.p.req.Run, round), true, func(state, detail string) {
			report(probeReport{set: set.name, round: round, state: state, detail: detail})
		})
		report(probeReport{set: set.name, round: round, ended: true})
	}()
}

// begin starts the run: the start's probes end, and the detection bound counts from now.
func (s *signalWatch) begin() {
	s.started = true
	s.w.mu.Lock()
	s.w.started = true
	s.w.mu.Unlock()
	s.cancelStart()
	clear(s.inFlight)
	s.arm()
}

// arm counts the detection bound from now.
func (s *signalWatch) arm() {
	s.bound = s.p.r.detectBound(s.p.r.now().Add(s.p.r.s.DetectBound), s.w)
}

// progress reads the build events' new lines: progress starts the run, or counts its bound again.
func (s *signalWatch) progress() bool {
	if !s.events.progress(s.p.temp) {
		return false
	}
	if s.started {
		s.arm()
	} else {
		s.begin()
	}
	return true
}

// take records a probe's report and answers the cause that stops the run, nil for none.
func (s *signalWatch) take(r probeReport) *noExecutor {
	if r.round != s.rounds[r.set] || r.round == 0 && s.started {
		return nil
	}
	if r.ended {
		s.inFlight[r.set] = false
		return nil
	}
	s.w.record(r.set, r.state, r.detail)
	if !s.started {
		if reason := startFault(r.state, r.set); reason != "" {
			return &noExecutor{reason, r.detail}
		}
		if s.w.every(func(state string) bool { return state == probeExecuted }) {
			s.begin()
		}
		return nil
	}
	switch {
	case r.state == probeRefused || r.state == probeFailed || r.state == probeAuthFailed:
		return &noExecutor{runner.ReasonExecutorStopped, fmt.Sprintf("after %s with no test result from the executor or a cache, the service answered the probe of %s %s: %s", s.p.r.s.DetectBound, r.set, r.state, r.detail)}
	case !unreachable(r.state):
		s.answered[r.set] = true
	}
	return nil
}

// passed is the detection bound's passing: a run not started is stalled, and a started run probes
// each set again whose probe has ended.
func (s *signalWatch) passed(ctx context.Context) *noExecutor {
	if s.progress() {
		return nil
	}
	if !s.started {
		if s.w.every(signal) {
			s.begin()
			return nil
		}
		return &noExecutor{notStarted(runner.ExecutorStalled), fmt.Sprintf("no worker took a probe and no test result came from the executor or a cache within %s of the run's first Bazel command: %s", s.p.r.s.DetectBound, s.w.describe())}
	}
	for _, set := range s.w.sets {
		if state, detail := s.w.state(set.name); s.rounds[set.name] > 0 && !s.answered[set.name] && unreachable(state) {
			return &noExecutor{runner.ReasonExecutorStopped, fmt.Sprintf("for %s with no test result from the executor or a cache, the probe of %s reached no service: %s", s.p.r.s.DetectBound, set.name, detail)}
		}
	}
	clear(s.answered)
	s.round++
	for _, set := range s.w.sets {
		if !s.inFlight[set.name] {
			s.send(ctx, set)
		}
	}
	s.w.mu.Lock()
	s.w.quiet++
	s.w.mu.Unlock()
	s.arm()
	return nil
}

// record keeps a state of set's latest probe; a queued stage after a worker took the action takes
// no signal back.
func (w *startSignal) record(set, state, detail string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !(state == probeQueued && signal(w.states[set])) {
		w.states[set], w.details[set] = state, detail
	}
}

// forget drops set's state, for a new probe of it.
func (w *startSignal) forget(set string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.states, set)
	delete(w.details, set)
}

func (w *startSignal) state(set string) (string, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.states[set], w.details[set]
}

// every says each set the run owes has a probe whose state holds of holds.
func (w *startSignal) every(holds func(state string) bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, set := range w.sets {
		if !holds(w.states[set.name]) {
			return false
		}
	}
	return true
}

func (w *startSignal) describe() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(w.states)) {
		parts = append(parts, name+" "+w.states[name])
	}
	if len(parts) == 0 {
		return "no probe answered"
	}
	return strings.Join(parts, ", ")
}

// buildEvents reads the build event files of a run's Bazel commands as they grow.
type buildEvents struct {
	offsets map[string]int64
	partial map[string][]byte
}

// progress says a build event file of the run's commands holds a test result that the executor or
// a cache gave: cachedLocally, executionInfo.cachedRemotely, or executionInfo.strategy "remote".
// It counts test results alone. In Bazel 8.9's build events those three fields exist only on a
// test result; an action reports how it ran in strategy_details, and many complete in Bazel's own
// process with no executor (FileWrite, SourceSymlinkManifest, RepoMappingManifest), so a completed
// action is no sign that the executor runs work.
func (b *buildEvents) progress(temp string) bool {
	paths, _ := filepath.Glob(filepath.Join(temp, "*", "bep.json"))
	more, _ := filepath.Glob(filepath.Join(temp, "*", "*", "bep.json"))
	if b.partial == nil {
		b.partial = map[string][]byte{}
	}
	for _, path := range append(paths, more...) {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		_, err = f.Seek(b.offsets[path], io.SeekStart)
		var data []byte
		if err == nil {
			data, err = io.ReadAll(f)
		}
		_ = f.Close()
		if err != nil {
			continue
		}
		b.offsets[path] += int64(len(data))
		data = append(b.partial[path], data...)
		last := bytes.LastIndexByte(data, '\n')
		b.partial[path] = slices.Clone(data[last+1:])
		scanner := bufio.NewScanner(bytes.NewReader(data[:last+1]))
		scanner.Buffer(make([]byte, 1<<20), 64<<20)
		for scanner.Scan() {
			var event struct {
				ID struct {
					TestResult json.RawMessage `json:"testResult"`
				} `json:"id"`
				TestResult struct {
					CachedLocally bool `json:"cachedLocally"`
					ExecutionInfo struct {
						Strategy       string `json:"strategy"`
						CachedRemotely bool   `json:"cachedRemotely"`
					} `json:"executionInfo"`
				} `json:"testResult"`
			}
			if json.Unmarshal(scanner.Bytes(), &event) == nil && event.ID.TestResult != nil &&
				(event.TestResult.CachedLocally || event.TestResult.ExecutionInfo.CachedRemotely || event.TestResult.ExecutionInfo.Strategy == "remote") {
				return true
			}
		}
	}
	return false
}

// healthProbes probes each set the runner's checkout owes, or the architecture's default set
// before the runner has a checkout, and answers each set's state after at most wait.
func (r *Runner) healthProbes(ctx context.Context, wait time.Duration) map[string]string {
	sets, err := owedSets(r.checkoutDir(), r.s.Arch)
	if err != nil {
		return map[string]string{r.s.Arch: probeFailed}
	}
	e, err := readEndpoint(r.s.Bazelrc)
	if err != nil {
		out := map[string]string{}
		for _, set := range sets {
			out[set.name] = probeUnreachable
		}
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	var mu sync.Mutex
	out := map[string]string{}
	var wg sync.WaitGroup
	for _, set := range sets {
		out[set.name] = probeQueued
		wg.Go(func() {
			e.probe(ctx, set, "health-"+r.now().UTC().Format(time.RFC3339Nano), false, func(state, _ string) {
				mu.Lock()
				out[set.name] = state
				mu.Unlock()
			})
		})
	}
	wg.Wait()
	return out
}
