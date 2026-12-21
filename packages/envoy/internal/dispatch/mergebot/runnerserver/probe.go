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
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// The states of a probe, as /v1/health names them: queued, the service holds the action and no
// worker has taken it; executing, a worker runs it; executed, it ran and exited 0; and the faults:
// refused (no worker serves the set), failed (it ran and did not exit 0, or the service answered it
// with another fault), auth_failed and unreachable.
const (
	probeQueued      = "queued"
	probeExecuting   = "executing"
	probeExecuted    = "executed"
	probeRefused     = "refused"
	probeFailed      = "failed"
	probeAuthFailed  = "auth_failed"
	probeUnreachable = "unreachable"
)

// signal says a probe's state shows that the service runs work: a worker took the action, or it
// completed with exit 0, which a service that reports no EXECUTING stage gives alone.
func signal(state string) bool { return state == probeExecuting || state == probeExecuted }

// fault is the run's unavailable reason for a probe's fault state of set, "" for none.
func fault(state, set string) string {
	switch state {
	case probeRefused:
		return runner.ExecutorRefused + ":" + set
	case probeFailed:
		return runner.ExecutorFailed + ":" + set
	case probeAuthFailed:
		return runner.AuthFailed
	case probeUnreachable:
		return runner.ExecutorUnreachable
	}
	return ""
}

// endpoint is the executor service the operator's file names, read as Bazel reads it: the last
// --remote_executor, --remote_instance_name and TLS option of a build or build:remote line (and
// of common), each --remote_header, and the credential helper that serves the service's host.
type endpoint struct {
	target   string
	host     string
	plain    bool
	instance string
	ca       string
	cert     string
	key      string
	headers  map[string]string
	helper   string
}

// readEndpoint reads the operator's file at path.
func readEndpoint(path string) (endpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return endpoint{}, err
	}
	e := endpoint{headers: map[string]string{}}
	var executor string
	helpers := map[string]string{}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "build", "build:remote", "common", "common:remote", "test:remote":
		default:
			continue
		}
		for _, option := range fields[1:] {
			name, value, _ := strings.Cut(strings.TrimPrefix(option, "--"), "=")
			switch name {
			case "remote_executor":
				executor = value
			case "remote_instance_name":
				e.instance = value
			case "tls_certificate":
				e.ca = value
			case "tls_client_certificate":
				e.cert = value
			case "tls_client_key":
				e.key = value
			case "remote_header":
				if header, v, ok := strings.Cut(value, "="); ok {
					e.headers[strings.ToLower(header)] = v
				}
			case "credential_helper":
				if scope, helper, ok := strings.Cut(value, "="); ok {
					helpers[scope] = helper
				} else {
					helpers[""] = value
				}
			}
		}
	}
	if executor == "" {
		return endpoint{}, errors.New("the operator's file names no --remote_executor")
	}
	if !strings.Contains(executor, "://") {
		executor = "grpcs://" + executor
	}
	u, err := url.Parse(executor)
	if err != nil || u.Host == "" || (u.Scheme != "grpc" && u.Scheme != "grpcs") {
		return endpoint{}, fmt.Errorf("the operator's file names the executor %q, which is no grpc:// or grpcs:// address", executor)
	}
	e.target, e.host, e.plain = u.Host, u.Hostname(), u.Scheme == "grpc"
	// The most specific scope that holds the host, as Bazel picks a credential helper: the host
	// itself, then the longest *.<domain> above it, then the helper with no scope.
	best := -1
	for scope, helper := range helpers {
		rank := -1
		switch {
		case scope == e.host:
			rank = 1 << 20
		case strings.HasPrefix(scope, "*.") && strings.HasSuffix(e.host, scope[1:]):
			rank = len(scope)
		case scope == "":
			rank = 0
		}
		if rank > best {
			best, e.helper = rank, helper
		}
	}
	return e, nil
}

// dial connects to the service with the file's TLS options and its credentials.
func (e endpoint) dial() (*grpc.ClientConn, error) {
	options := []grpc.DialOption{grpc.WithPerRPCCredentials(e)}
	if e.plain {
		options[0] = grpc.WithPerRPCCredentials(insecureCredentials{e})
		options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		config := &tls.Config{ServerName: e.host, MinVersion: tls.VersionTLS12}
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
	return grpc.NewClient(e.target, options...)
}

// GetRequestMetadata is each call's headers: the file's --remote_header values, then the headers
// its credential helper gives for the service, by Bazel's credential helper protocol.
func (e endpoint) GetRequestMetadata(ctx context.Context, uri ...string) (map[string]string, error) {
	headers := maps.Clone(e.headers)
	if e.helper == "" {
		return headers, nil
	}
	request, err := json.Marshal(map[string]string{"uri": "https://" + e.target})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, e.helper, "get")
	cmd.Stdin = bytes.NewReader(request)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "the credential helper %s failed: %v: %s", e.helper, err, tail(stderr.Bytes()))
	}
	var answer struct {
		Headers map[string][]string `json:"headers"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "the credential helper %s printed no headers: %v", e.helper, err)
	}
	for name, values := range answer.Headers {
		headers[strings.ToLower(name)] = strings.Join(values, ",")
	}
	return headers, nil
}

// RequireTransportSecurity is true: the credentials ride only over TLS, except to a service the
// operator names with grpc://, whose calls insecureCredentials carries.
func (endpoint) RequireTransportSecurity() bool { return true }

type insecureCredentials struct{ endpoint }

func (insecureCredentials) RequireTransportSecurity() bool { return false }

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

// probe sends one small action of set to the service, /bin/true on the set's platform, which no
// cache may answer, and reports each state the service shows of it until it ends, or until ctx
// does. It ends on the first fault, and on executed.
func (e endpoint) probe(ctx context.Context, set probeSet, nonce string, report func(state, detail string)) {
	conn, err := e.dial()
	if err != nil {
		report(probeUnreachable, err.Error())
		return
	}
	defer conn.Close()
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
	cas := repb.NewContentAddressableStorageClient(conn)
	uploaded, err := cas.BatchUpdateBlobs(ctx, &repb.BatchUpdateBlobsRequest{InstanceName: e.instance, Requests: []*repb.BatchUpdateBlobsRequest_Request{
		{Digest: commandDigest, Data: commandBlob}, {Digest: actionDigest, Data: actionBlob},
	}})
	if err != nil {
		report(stateOf(err), "the upload of the probe: "+err.Error())
		return
	}
	for _, response := range uploaded.GetResponses() {
		if code := codes.Code(response.GetStatus().GetCode()); code != codes.OK {
			report(stateOfCode(code), "the upload of the probe: "+response.GetStatus().GetMessage())
			return
		}
	}
	stream, err := repb.NewExecutionClient(conn).Execute(ctx, &repb.ExecuteRequest{InstanceName: e.instance, ActionDigest: actionDigest, SkipCacheLookup: true})
	if err != nil {
		report(stateOf(err), err.Error())
		return
	}
	for {
		operation, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			report(probeFailed, "the service ended the probe's stream before the probe completed")
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				report(stateOf(err), err.Error())
			}
			return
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
			report(stateOfCode(codes.Code(failure.GetCode())), failure.GetMessage())
			return
		}
		var response repb.ExecuteResponse
		if err := operation.GetResponse().UnmarshalTo(&response); err != nil {
			report(probeFailed, "the probe's answer is no ExecuteResponse: "+err.Error())
			return
		}
		if code := codes.Code(response.GetStatus().GetCode()); code != codes.OK {
			report(stateOfCode(code), response.GetStatus().GetMessage())
			return
		}
		if exit := response.GetResult().GetExitCode(); exit != 0 {
			report(probeFailed, fmt.Sprintf("/bin/true exited %d on the set's worker", exit))
			return
		}
		report(probeExecuted, "")
		return
	}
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

// noExecutor is the cause of a run that the start signal stopped: no executor started its work.
type noExecutor struct{ reason, detail string }

func (e *noExecutor) Error() string { return e.reason + ": " + e.detail }

// startSignal watches whether the executor service starts the run's work: a probe for each set
// the run owes, and the build events of the run's Bazel commands. A probe's fault stops the run at
// once; at the detection bound, counted from the run's request, a run with no signal from some
// set's probe and no progress in its build events (a test result the executor or a cache gave) is
// stalled, and stops. Progress ends the watch at once; a signal of every set lets the bound pass;
// the run's end ends it too.
type startSignal struct {
	sets    []probeSet
	mu      sync.Mutex
	states  map[string]string
	details map[string]string
	// done is closed when the watch ends.
	done chan struct{}
}

// watchStart starts the watch of p's run. stop cancels the run with its cause; the watch ends
// when ctx does.
func (p *pass) watchStart(ctx context.Context, stop context.CancelCauseFunc) {
	e, err := readEndpoint(p.r.s.Bazelrc)
	if err != nil {
		stop(&noExecutor{runner.ExecutorUnreachable, err.Error()})
		return
	}
	sets, err := owedSets(p.checkout.dir, p.r.s.Arch)
	if err != nil {
		stop(&noExecutor{runner.ExecutorRefused + ":arch=" + p.r.s.Arch, err.Error()})
		return
	}
	w := &startSignal{sets: sets, states: map[string]string{}, details: map[string]string{}, done: make(chan struct{})}
	// The build event files of the run's Bazel commands, followed by the kernel's notice of each
	// write (inotify), not read on a clock.
	watch, grew, err := watchBuildEvents(p.temp)
	if err != nil {
		stop(&noExecutor{runner.ReasonRunnerSetup, "the run's build events cannot be watched: " + err.Error()})
		return
	}
	probes, cancelProbes := context.WithCancel(ctx)
	faults := make(chan *noExecutor, len(sets))
	for _, set := range sets {
		go e.probe(probes, set, p.req.Run, func(state, detail string) {
			w.mu.Lock()
			// A queued stage after a worker took the action takes no signal back.
			if !(state == probeQueued && signal(w.states[set.name])) {
				w.states[set.name], w.details[set.name] = state, detail
			}
			w.mu.Unlock()
			if reason := fault(state, set.name); reason != "" {
				faults <- &noExecutor{reason, detail}
			}
		})
	}
	go func() {
		defer close(w.done)
		defer cancelProbes()
		defer watch.Close()
		bound := p.r.detectBound(p.requestedAt.Add(p.r.s.DetectBound), w)
		events := &buildEvents{offsets: map[string]int64{}}
		if events.progress(p.temp) {
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case fault := <-faults:
				stop(fault)
				return
			case <-grew:
				if events.progress(p.temp) {
					return
				}
			case <-bound:
				if events.progress(p.temp) || w.signalled() {
					return
				}
				stop(&noExecutor{runner.ExecutorStalled, fmt.Sprintf("no worker took a probe and no test result came from the executor or a cache within %s of the run's request: %s", p.r.s.DetectBound, w.describe())})
				return
			}
		}
	}()
}

// clockBound passes a run's detection bound at at, on the clock.
func clockBound(at time.Time, _ *startSignal) <-chan time.Time { return time.After(time.Until(at)) }

// signalled says each set the run owes has a probe that shows a signal.
func (w *startSignal) signalled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, set := range w.sets {
		if !signal(w.states[set.name]) {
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
			e.probe(ctx, set, "health-"+r.now().UTC().Format(time.RFC3339Nano), func(state, _ string) {
				mu.Lock()
				out[set.name] = state
				mu.Unlock()
			})
		})
	}
	wg.Wait()
	return out
}
