package runner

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

	"github.com/sjawhar/envoy/testexec"
)

// fakeREAPI is an executor service that answers each probe as answer says for the probe's set,
// and, where token is set, refuses every call whose authorization header is not it.
type fakeREAPI struct {
	repb.UnimplementedExecutionServer
	repb.UnimplementedContentAddressableStorageServer
	answer func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error
	token  string
	// onRec, where set, learns the fixture's record directory before the run starts.
	onRec func(rec string)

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

// detect is the probe tests' detection bound, in place of 120 s; a long command runs three times
// it, as the plan's 180 s action outlasts 120 s. It is 5 s, not the 2 s these tests first had: a
// probe's dial, upload and Execute take longer than 2 s on a loaded machine, and a bound a busy
// machine misses makes a healthy run read as stalled.
const detect = 5 * time.Second

// probeRun runs one staging push on an x86_64 runner whose selection holds one browser test, so its
// only test command is its part's, against f; mode files of the fake bazel set how that command
// behaves. It answers the run's result and how long it took from its request.
func probeRun(t *testing.T, f *fakeREAPI, files map[string]string, modes ...string) (Result, time.Duration) {
	t.Helper()
	fx := newRunFixture(t)
	if f.onRec != nil {
		f.onRec(fx.rec)
	}
	fx.useREAPI(t, serveREAPI(t, f))
	selection := `{"complete": true, "route": "group", "head_sha": "@SHA@", "legs": {"test-arm64": {"1": {"labels": []}}, "test-x86_64": {"1": {"labels": []}}, "test-browser": {"1": {"labels": ["//c:c_test"]}}}}`
	for name, content := range map[string]string{"selection.json": selection, "test-sleep": fmt.Sprint(int(3 * detect / time.Second))} {
		if err := os.WriteFile(filepath.Join(fx.rec, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range modes {
		if err := os.WriteFile(filepath.Join(fx.rec, mode), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := fx.runner(t, "x86_64")
	// A bound past the longest command, so a run the watch misses ends run_bound, not hangs.
	r.s.DetectBound, r.s.RunBound = detect, 5*detect
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, files)
	result := start(t, r, testRequest("probe", "automation/merge-bot-run", stagingA, 1, staged, main))
	return result, result.EndedAt.Sub(result.RequestedAt)
}

// 1. A healthy remote action still running past the bound: the probe reaches EXECUTING within
// seconds, and the run's verdict waits for Bazel.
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
	if result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}); result.Verdict != Green || took < 3*detect {
		t.Fatalf("the run is %s %q after %s, want green after its %s test command", result.Verdict, result.Reason, took, 3*detect)
	}
}

// 2. An executor that never starts work: the probe stays QUEUED, no action completes, and at the
// bound the run is unavailable: executor_stalled.
func TestAnExecutorThatNeverStartsIsStalled(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return held(stream)
	}}
	result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}, "hang")
	if result.Verdict != Unavailable || result.Reason != "executor_stalled" || took < detect || took > detect+30*time.Second {
		t.Fatalf("the run is %s %q after %s, want unavailable executor_stalled at the %s bound", result.Verdict, result.Reason, took, detect)
	}
}

// The inotify watch sees a test result the cache gave as soon as Bazel writes it, and that ends
// the start signal's watch: a probe that fails two seconds later, while the cached run's test
// command still runs, stops nothing, and the run is green.
func TestProgressSeenAtOnceEndsTheWatch(t *testing.T) {
	t.Parallel()
	var cached atomic.Pointer[string]
	f := &fakeREAPI{onRec: func(rec string) {
		mark := filepath.Join(rec, "cached")
		cached.Store(&mark)
	}}
	f.answer = func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		// Fail the probe only after Bazel wrote the cached test result, and a moment more.
		for {
			if mark := cached.Load(); mark != nil {
				if _, err := os.Stat(*mark); err == nil {
					break
				}
			}
			select {
			case <-stream.Context().Done():
				return nil
			case <-time.After(20 * time.Millisecond):
			}
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-time.After(300 * time.Millisecond):
		}
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return completed(stream, 1)
	}
	if result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}, "actions"); result.Verdict != Green || took < 3*detect {
		t.Fatalf("the cached run is %s %q after %s, want green after its %s test command", result.Verdict, result.Reason, took, 3*detect)
	}
}

// 3. A wholly cached run: every action completes as a cache hit within seconds, and the run is
// green with no watchdog action, while the probe stays QUEUED.
func TestACachedRunIsGreenWhileTheProbeWaits(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return held(stream)
	}}
	if result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}, "actions"); result.Verdict != Green || took < 3*detect {
		t.Fatalf("the cached run is %s %q after %s, want green after its %s test command", result.Verdict, result.Reason, took, 3*detect)
	}
}

// 4. A probe that goes from QUEUED to a successful COMPLETED with no EXECUTING update: the
// service ran work, and nothing fires.
func TestACompletedProbeIsASignal(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return completed(stream, 0)
	}}
	if result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}); result.Verdict != Green || took < 3*detect {
		t.Fatalf("the run is %s %q after %s, want green after its %s test command", result.Verdict, result.Reason, took, 3*detect)
	}
}

// 5. A probe that completes with a non-zero exit: unavailable: executor_failed:<set>, without
// waiting for the bound.
func TestAProbeThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return completed(stream, 1)
	}}
	result, took := probeRun(t, f, map[string]string{"a.txt": "a\n"}, "hang")
	if result.Verdict != Unavailable || result.Reason != "executor_failed:arch=x86_64" || took >= detect {
		t.Fatalf("the run is %s %q after %s, want unavailable executor_failed:arch=x86_64 before the %s bound", result.Verdict, result.Reason, took, detect)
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
	result, _ := probeRun(t, f, map[string]string{"bazel/remote/property-sets.json": sets}, "hang")
	if result.Verdict != Unavailable || result.Reason != "executor_refused:arch=x86_64,docker=1" {
		t.Fatalf("the run is %s %q, want unavailable executor_refused:arch=x86_64,docker=1", result.Verdict, result.Reason)
	}
}

// A tree whose property-set list names no set of the runner's architecture is refused, naming the
// architecture's set as every other set is named: executor_refused:arch=<arch>.
func TestATreeThatListsNoSetOfTheArchitectureIsRefused(t *testing.T) {
	t.Parallel()
	result, _ := probeRun(t, healthyREAPI(), map[string]string{"bazel/remote/property-sets.json": `[{"arch": "arm64"}]`}, "hang")
	if result.Verdict != Unavailable || result.Reason != "executor_refused:arch=x86_64" {
		t.Fatalf("the run is %s %q, want unavailable executor_refused:arch=x86_64", result.Verdict, result.Reason)
	}
}

// A service that refuses the runner's credential is auth_failed; one that needs the credential
// its helper gives is reached with it.
func TestTheCredentialHelperIsTheProbesCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, helped string
		verdict      Verdict
		reason       string
	}{
		{"the helper's credential", "Bearer good", Green, ""},
		{"another credential", "Bearer stale", Unavailable, "auth_failed"},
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
			for name, content := range map[string]string{"test-sleep": "0"} {
				if err := os.WriteFile(filepath.Join(fx.rec, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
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
	r.s.DetectBound, r.s.RunBound = detect, 5*detect
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("closed", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != Unavailable || result.Reason != "executor_unreachable" {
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
