package runnerserver

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/testexec"
)

// fakeREAPI is an executor service that answers each probe as answer says for the probe's set,
// and, where token is set, refuses every call whose authorization header is not it.
type fakeREAPI struct {
	repb.UnimplementedExecutionServer
	repb.UnimplementedContentAddressableStorageServer
	answer func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error
	token  string

	mu    sync.Mutex
	blobs map[string][]byte
	sets  []string
}

// stage sends one stage of the probe's operation.
func stage(stream grpc.ServerStreamingServer[longrunningpb.Operation], s repb.ExecutionStage_Value) error {
	md, err := anypb.New(&repb.ExecuteOperationMetadata{Stage: s})
	if err != nil {
		return err
	}
	return stream.Send(&longrunningpb.Operation{Name: "probe", Metadata: md})
}

// completed ends the probe's operation with its action's exit.
func completed(stream grpc.ServerStreamingServer[longrunningpb.Operation], exit int32) error {
	md, err := anypb.New(&repb.ExecuteOperationMetadata{Stage: repb.ExecutionStage_COMPLETED})
	if err != nil {
		return err
	}
	response, err := anypb.New(&repb.ExecuteResponse{Result: &repb.ActionResult{ExitCode: exit}, Status: &statuspb.Status{}})
	if err != nil {
		return err
	}
	return stream.Send(&longrunningpb.Operation{Name: "probe", Metadata: md, Done: true, Result: &longrunningpb.Operation_Response{Response: response}})
}

// held keeps the stream open until the probe goes.
func held(stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	<-stream.Context().Done()
	return nil
}

func (f *fakeREAPI) authorized(ctx context.Context) error {
	if f.token == "" {
		return nil
	}
	if md, _ := metadata.FromIncomingContext(ctx); slices.Contains(md.Get("authorization"), f.token) {
		return nil
	}
	return status.Error(codes.Unauthenticated, "no credential this service accepts")
}

func (f *fakeREAPI) BatchUpdateBlobs(ctx context.Context, req *repb.BatchUpdateBlobsRequest) (*repb.BatchUpdateBlobsResponse, error) {
	if err := f.authorized(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &repb.BatchUpdateBlobsResponse{}
	for _, r := range req.GetRequests() {
		f.blobs[r.GetDigest().GetHash()] = r.GetData()
		out.Responses = append(out.Responses, &repb.BatchUpdateBlobsResponse_Response{Digest: r.GetDigest(), Status: &statuspb.Status{}})
	}
	return out, nil
}

func (f *fakeREAPI) Execute(req *repb.ExecuteRequest, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	if err := f.authorized(stream.Context()); err != nil {
		return err
	}
	if !req.GetSkipCacheLookup() {
		return status.Error(codes.InvalidArgument, "the probe asked for a cache lookup")
	}
	f.mu.Lock()
	var action repb.Action
	err := proto.Unmarshal(f.blobs[req.GetActionDigest().GetHash()], &action)
	f.mu.Unlock()
	if err != nil || !action.GetDoNotCache() {
		return status.Error(codes.InvalidArgument, "the probe's action is not uploaded, or may be cached")
	}
	properties := map[string]string{}
	for _, p := range action.GetPlatform().GetProperties() {
		if p.GetName() != "OSFamily" {
			properties[p.GetName()] = p.GetValue()
		}
	}
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		parts = append(parts, key+"="+properties[key])
	}
	set := strings.Join(parts, ",")
	f.mu.Lock()
	f.sets = append(f.sets, set)
	f.mu.Unlock()
	return f.answer(set, stream)
}

// serveREAPI serves f on a port of the test's and answers its address.
func serveREAPI(t *testing.T, f *fakeREAPI) string {
	t.Helper()
	f.blobs = map[string][]byte{}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	repb.RegisterExecutionServer(server, f)
	repb.RegisterContentAddressableStorageServer(server, f)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

// healthyREAPI starts each probe at once and completes it.
func healthyREAPI() *fakeREAPI {
	return &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return completed(stream, 0)
	}}
}

// detect is the detection bound of the probe test that runs on the clock, in place of 120 s.
const detect = 2 * time.Second

// backstop is the probe tests' run bound, past any run their facts decide, so a run the start
// signal's watch misses ends run_bound, not hangs.
const backstop = time.Minute

// never is a bound that never passes: only a probe's fault or the run's progress ends the watch.
func never(string, *startSignal) bool { return false }

// probeRun runs one staging push on an x86_64 runner whose selection holds one browser test, so its
// only test command is its part's, against f; mode files of the fake bazel set how that command
// behaves. Where bound is nil, the run's detection bound passes on the clock, detect after the
// run's request. Otherwise it passes as passWhen says, and the part's test command holds until the
// start signal's watch ends. It answers the run's result, how long it took from its request, and
// whether the test command saw the watch end while it held.
func probeRun(t *testing.T, f *fakeREAPI, files map[string]string, bound func(rec string, w *startSignal) bool, modes ...string) (runner.Result, time.Duration, bool) {
	t.Helper()
	fx := newRunFixture(t)
	fx.useREAPI(t, serveREAPI(t, f))
	selection := `{"complete": true, "route": "group", "head_sha": "@SHA@", "legs": {"test-arm64": {"1": {"labels": []}}, "test-x86_64": {"1": {"labels": []}}, "test-browser": {"1": {"labels": ["//c:c_test"]}}}}`
	if err := os.WriteFile(filepath.Join(fx.rec, "selection.json"), []byte(selection), 0o600); err != nil {
		t.Fatal(err)
	}
	if bound != nil {
		modes = append(modes, "hold")
	}
	for _, mode := range modes {
		if err := os.WriteFile(filepath.Join(fx.rec, mode), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := fx.runner(t, "x86_64")
	r.s.DetectBound, r.s.RunBound = detect, backstop
	if bound != nil {
		passWhen(t, r, fx.rec, bound)
	}
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, files)
	result := start(t, r, testRequest("probe", "automation/merge-bot-run", stagingA, 1, staged, main))
	return result, result.EndedAt.Sub(result.RequestedAt), slices.Contains(fx.steps(t, "x86_64"), "watched")
}

// passWhen makes r pass a run's detection bound once bound holds of rec and the run's start
// signal, polled every 10 ms, and never on the clock: the steps before the run's commands take a
// time the test cannot bound, and under Bazel's parallel tests they outlasted a bound of 2 s from
// the run's request. When the start signal's watch ends, it writes rec/watch-ended, which the fake
// bazel's hold waits for.
func passWhen(t *testing.T, r *Runner, rec string, bound func(rec string, w *startSignal) bool) {
	var ended atomic.Pointer[chan struct{}]
	r.detectBound = func(_ time.Time, w *startSignal) <-chan time.Time {
		passed, end := make(chan time.Time), make(chan struct{})
		ended.Store(&end)
		go func() {
			defer close(end)
			defer func() {
				<-w.done
				_ = os.WriteFile(filepath.Join(rec, "watch-ended"), nil, 0o600)
			}()
			for !bound(rec, w) {
				select {
				case <-w.done:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
			select {
			case passed <- time.Now():
			case <-w.done:
			}
		}()
		return passed
	}
	// The run's end ends its watch, and the marker's write ends before the test's directories go.
	t.Cleanup(func() {
		if end := ended.Load(); end != nil {
			<-*end
		}
	})
}

// probeState says the run's start signal holds state for set.
func probeState(w *startSignal, set, state string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.states[set] == state
}

// testCommandStarted says the part's test command of the x86_64 runner has started.
func testCommandStarted(rec string) bool {
	data, _ := os.ReadFile(filepath.Join(rec, "x86_64.order"))
	return slices.Contains(strings.Split(string(data), "\n"), "tests")
}

// cachedResultWritten says the fake bazel wrote the cached test result to the build events.
func cachedResultWritten(rec string, _ *startSignal) bool {
	_, err := os.Stat(filepath.Join(rec, "cached"))
	return err == nil
}

// 1. A healthy remote action still running past the bound: the probe reaches EXECUTING, the bound
// passes while the run's test command runs, and the run's verdict waits for Bazel.
func TestARunningExecutorIsNoStall(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return held(stream)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, func(rec string, w *startSignal) bool {
		return probeState(w, "arch=x86_64", probeExecuting) && testCommandStarted(rec)
	})
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the run is %s %q, and its test command saw the watch end: %t; want green, the watch ended at the bound while the command ran", result.Verdict, result.Reason, watched)
	}
}

// 2. An executor that never starts work: the probe stays QUEUED, no action completes, and at the
// bound the run is unavailable: executor_stalled. The bound passes on the clock here: nothing else
// can end the watch, so the time the run's steps take moves only when the stop comes.
func TestAnExecutorThatNeverStartsIsStalled(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return held(stream)
	}}
	result, took, _ := probeRun(t, f, map[string]string{"a.txt": "a\n"}, nil, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "executor_stalled" || took < detect || took > detect+30*time.Second {
		t.Fatalf("the run is %s %q after %s, want unavailable executor_stalled at the %s bound", result.Verdict, result.Reason, took, detect)
	}
}

// The inotify watch sees a test result the cache gave as soon as Bazel writes it, and that ends the
// start signal's watch with no bound to pass: the probe, still QUEUED, ends with the watch while
// the cached run's test command holds, so no later answer of it can stop the run, and the run is
// green.
func TestProgressSeenAtOnceEndsTheWatch(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return held(stream)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, never, "actions")
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the cached run is %s %q, and its test command saw the watch end: %t; want green, the watch ended by the cached result while the command ran", result.Verdict, result.Reason, watched)
	}
}

// 3. A wholly cached run: every action completes as a cache hit, and the run is green with no
// watchdog action, while the probe stays QUEUED: the bound passes once Bazel wrote the cached test
// result, while the test command runs.
func TestACachedRunIsGreenWhileTheProbeWaits(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return held(stream)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, cachedResultWritten, "actions")
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the cached run is %s %q, and its test command saw the watch end: %t; want green, the watch ended while the command ran", result.Verdict, result.Reason, watched)
	}
}

// 4. A probe that goes from QUEUED to a successful COMPLETED with no EXECUTING update: the
// service ran work, and at the bound, which passes while the run's test command runs, nothing
// fires.
func TestACompletedProbeIsASignal(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return completed(stream, 0)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, func(rec string, w *startSignal) bool {
		return probeState(w, "arch=x86_64", probeExecuted) && testCommandStarted(rec)
	})
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the run is %s %q, and its test command saw the watch end: %t; want green, the watch ended at the bound while the command ran", result.Verdict, result.Reason, watched)
	}
}

// 5. A probe that completes with a non-zero exit: unavailable: executor_failed:<set>, without
// waiting for the bound, which never passes here.
func TestAProbeThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return completed(stream, 1)
	}}
	result, _, _ := probeRun(t, f, map[string]string{"a.txt": "a\n"}, never, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "executor_failed:arch=x86_64" {
		t.Fatalf("the run is %s %q, want unavailable executor_failed:arch=x86_64 with no bound passed", result.Verdict, result.Reason)
	}
}

// A set no worker serves (FAILED_PRECONDITION) is unavailable: executor_refused:<set>, naming the
// set, while the other sets' probes run; never green and never a local run.
func TestASetNoWorkerServesIsRefused(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if strings.Contains(set, "docker=1") {
			return status.Error(codes.FailedPrecondition, "no workers exist for this platform")
		}
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return held(stream)
	}}
	sets := `[{"arch": "arm64"}, {"arch": "x86_64"}, {"arch": "x86_64", "docker": "1"}]`
	result, _, _ := probeRun(t, f, map[string]string{"bazel/remote/property-sets.json": sets}, never, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "executor_refused:arch=x86_64,docker=1" {
		t.Fatalf("the run is %s %q, want unavailable executor_refused:arch=x86_64,docker=1", result.Verdict, result.Reason)
	}
}

// A tree whose property-set list names no set of the runner's architecture is refused, naming the
// architecture's set as every other set is named: executor_refused:arch=<arch>.
func TestATreeThatListsNoSetOfTheArchitectureIsRefused(t *testing.T) {
	t.Parallel()
	result, _, _ := probeRun(t, healthyREAPI(), map[string]string{"bazel/remote/property-sets.json": `[{"arch": "arm64"}]`}, nil, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "executor_refused:arch=x86_64" {
		t.Fatalf("the run is %s %q, want unavailable executor_refused:arch=x86_64", result.Verdict, result.Reason)
	}
}

// A service that refuses the runner's credential is auth_failed; one that needs the credential
// its helper gives is reached with it.
func TestTheCredentialHelperIsTheProbesCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, helped string
		verdict      runner.Verdict
		reason       string
	}{
		{"the helper's credential", "Bearer good", runner.Green, ""},
		{"another credential", "Bearer stale", runner.Unavailable, "auth_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthyREAPI()
			f.token = "Bearer good"
			fx := newRunFixture(t)
			address := serveREAPI(t, f)
			helper := filepath.Join(t.TempDir(), "helper")
			if err := testexec.WriteFile(helper, []byte(fmt.Sprintf("#!/bin/sh\ncat >/dev/null\nprintf '{\"headers\":{\"Authorization\":[\"%s\"]}}'\n", tc.helped)), 0o755); err != nil {
				t.Fatal(err)
			}
			fx.useREAPI(t, address, "build:remote --credential_helper=127.0.0.1="+helper)
			r := fx.runner(t, "arm64")
			main := fx.origin.tip(t, "main")
			staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
			if result := start(t, r, testRequest("auth", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != tc.verdict || result.Reason != tc.reason {
				t.Fatalf("the run is %s %q, want %s %q", result.Verdict, result.Reason, tc.verdict, tc.reason)
			}
		})
	}
}

// No connection to the service is unavailable: executor_unreachable.
func TestNoConnectionIsUnreachable(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	_ = listener.Close()
	fx := newRunFixture(t)
	fx.useREAPI(t, closed)
	if err := os.WriteFile(filepath.Join(fx.rec, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := fx.runner(t, "arm64")
	r.s.RunBound = backstop
	passWhen(t, r, fx.rec, never)
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("closed", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Unavailable || result.Reason != "executor_unreachable" {
		t.Fatalf("the run is %s %q, want unavailable executor_unreachable", result.Verdict, result.Reason)
	}
}

// The health probes each set and names its state.
func TestHealthNamesEachSetsProbe(t *testing.T) {
	t.Parallel()
	fx := newRunFixture(t)
	fx.useREAPI(t, serveREAPI(t, healthyREAPI()))
	r := fx.runner(t, "x86_64")
	if health := r.Health(context.Background()); !maps.Equal(health.Probes, map[string]string{"arch=x86_64": "executed"}) {
		t.Fatalf("health's probes are %v, want arch=x86_64 executed", health.Probes)
	}
	unreachable := newRunFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	_ = listener.Close()
	unreachable.useREAPI(t, closed)
	if health := unreachable.runner(t, "x86_64").Health(context.Background()); health.Probes["arch=x86_64"] != "unreachable" {
		t.Fatalf("health's probes with no service are %v, want arch=x86_64 unreachable", health.Probes)
	}
}
