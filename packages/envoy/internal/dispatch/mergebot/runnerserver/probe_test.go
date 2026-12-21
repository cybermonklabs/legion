package runnerserver

import (
	"bytes"
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// fakeREAPI is an executor service that answers each probe as answer says for the probe's set, and
// each WaitExecution of the probe's operation as resume says, and, where token is set, refuses
// every call whose authorization header is not it. It reads an action from its own CAS, or, where
// cas is set, from that cache service's, as an executor reads the storage its deployment's cache
// endpoint fronts. It refuses a probe that asks for a cache lookup, may be cached, or does not run
// before the run's own actions, which run at Bazel's default priority, 0: a probe's priority is
// -100. It keeps each call it took.
type fakeREAPI struct {
	repb.UnimplementedExecutionServer
	repb.UnimplementedContentAddressableStorageServer
	answer func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error
	resume func(stream grpc.ServerStreamingServer[longrunningpb.Operation]) error
	token  string
	cas    *fakeREAPI

	mu    sync.Mutex
	blobs map[string][]byte
	sets  []string
	calls []call
}

// call is one call a fake service took: its method (upload, execute or wait), the instance or
// operation it named, and its headers.
type call struct {
	method, name string
	headers      metadata.MD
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

// queuedAndHeld leaves the probe queued until it goes.
func queuedAndHeld(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
		return err
	}
	return held(stream)
}

// executingAndHeld runs the probe until it goes.
func executingAndHeld(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
		return err
	}
	if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
		return err
	}
	return held(stream)
}

// refused is the answer of a service no worker of the set serves.
func refused(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	return status.Error(codes.FailedPrecondition, "no workers exist for this platform")
}

// failing runs the probe, which exits 1.
func failing(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
		return err
	}
	return completed(stream, 1)
}

// unavailable is a scheduler's answer while it cannot take work.
func unavailable(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	return status.Error(codes.Unavailable, "the scheduler is starting")
}

// inTurn answers the first probe with first, and each later probe with later.
func inTurn(first, later func(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error) func(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	var calls atomic.Int32
	return func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if calls.Add(1) == 1 {
			return first(set, stream)
		}
		return later(set, stream)
	}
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
	f.took(ctx, "upload", req.GetInstanceName())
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
	f.took(stream.Context(), "execute", req.GetInstanceName())
	if !req.GetSkipCacheLookup() {
		return status.Error(codes.InvalidArgument, "the probe asked for a cache lookup")
	}
	if priority := req.GetExecutionPolicy().GetPriority(); priority != -100 {
		return status.Errorf(codes.InvalidArgument, "the probe's priority is %d, not -100", priority)
	}
	cas := f
	if f.cas != nil {
		cas = f.cas
	}
	cas.mu.Lock()
	var action repb.Action
	err := proto.Unmarshal(cas.blobs[req.GetActionDigest().GetHash()], &action)
	cas.mu.Unlock()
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

// WaitExecution answers a wait on the probe's operation, the only one the service names, as resume
// says; it knows no other operation.
func (f *fakeREAPI) WaitExecution(req *repb.WaitExecutionRequest, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
	if err := f.authorized(stream.Context()); err != nil {
		return err
	}
	f.took(stream.Context(), "wait", req.GetName())
	if req.GetName() != "probe" {
		return status.Errorf(codes.NotFound, "no operation %q", req.GetName())
	}
	if f.resume == nil {
		return status.Error(codes.Unimplemented, "this service answers no WaitExecution")
	}
	return f.resume(stream)
}

// took keeps a call of method naming name, with its headers.
func (f *fakeREAPI) took(ctx context.Context, method, name string) {
	headers, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{method: method, name: name, headers: headers})
}

// taken is each call the service took, in its order.
func (f *fakeREAPI) taken() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// probes is how many probes the service was asked to run.
func (f *fakeREAPI) probes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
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

// closedAddress is an address no service listens on.
func closedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	_ = listener.Close()
	return closed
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

// never is a condition that never holds: no bound passes, or the test command is never released.
func never(string, *startSignal) bool { return false }

// probeRun runs one staging push on an x86_64 runner whose selection holds one browser test, so its
// only test command is its part's, against f; mode files of the fake bazel set how that command
// behaves. Where bound is nil, each bound passes as clockAfterFirstBazel passes it. Otherwise each
// bound passes as passWhen says, and the part's test command holds until release holds. It answers
// the run's result, how long it took from its request, and whether the test command was released
// while it held.
func probeRun(t *testing.T, f *fakeREAPI, files map[string]string, bound, release func(rec string, w *startSignal) bool, modes ...string) (runner.Result, time.Duration, bool) {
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
		passWhen(t, r, fx.rec, bound, release)
	} else {
		r.detectBound = clockAfterFirstBazel
	}
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, files)
	result := start(t, r, testRequest("probe", "automation/merge-bot-run", stagingA, 1, staged, main))
	return result, result.EndedAt.Sub(result.RequestedAt), slices.Contains(fx.steps(t, "x86_64"), "watched")
}

// clockAfterFirstBazel passes each detection bound armed after the run's first Bazel command on
// the clock, and never the history step's, which the steps before the run's commands outlasted
// under Bazel's parallel tests, at 2 s from the run's request.
func clockAfterFirstBazel(at time.Time, w *startSignal) <-chan time.Time {
	select {
	case <-w.bazel:
		return clockBound(at, w)
	default:
		return nil
	}
}

// passWhen makes r pass each detection bound of a run, the history step's among them, once bound
// holds of rec and the run's start signal, and never on the clock: the steps before the run's
// commands take a time the test cannot bound, and under Bazel's parallel tests they outlasted a
// bound of 2 s from the run's request. Once release holds, it writes rec/watch-ended, which
// releases the fake bazel's hold. Each condition is read every 10 ms until it holds or the start
// signal's watch ends.
func passWhen(t *testing.T, r *Runner, rec string, bound, release func(rec string, w *startSignal) bool) {
	var wg sync.WaitGroup
	var once sync.Once
	r.detectBound = func(_ time.Time, w *startSignal) <-chan time.Time {
		once.Do(func() {
			wg.Go(func() {
				if holds(w, func() bool { return release(rec, w) }) {
					_ = os.WriteFile(filepath.Join(rec, "watch-ended"), nil, 0o600)
				}
			})
		})
		passed := make(chan time.Time)
		wg.Go(func() {
			if holds(w, func() bool { return bound(rec, w) }) {
				select {
				case passed <- time.Now():
				case <-w.done:
				}
			}
		})
		return passed
	}
	// The run's end ends its watch, and each write ends before the test's directories go.
	t.Cleanup(wg.Wait)
}

// commitScript makes a commit on parent at ref that writes content as the executable script at
// path, and answers its id.
func commitScript(t *testing.T, o origin, ref, parent, path, content string) string {
	t.Helper()
	var stream bytes.Buffer
	fmt.Fprintf(&stream, "commit refs/heads/%s\ncommitter CI <ci@example.com> %d +0000\n", ref, time.Now().Unix())
	writeData(&stream, "on "+parent)
	fmt.Fprintf(&stream, "from %s\nM 100755 inline %s\n", parent, path)
	writeData(&stream, content)
	runGit(t, o.dir(), stream.Bytes(), "fast-import", "--quiet", "--force")
	return runGit(t, o.dir(), nil, "rev-parse", "refs/heads/"+ref)
}

// heldBase is the repository's base script, which first marks rec/base-held and holds the history
// step for 5 s, or until the run interrupts it.
func heldBase(t *testing.T, rec string) string {
	t.Helper()
	shebang, rest, _ := strings.Cut(script(t, ".github/scripts/edited-migrations-base.sh"), "\n")
	return shebang + "\n" + fmt.Sprintf("touch '%s/base-held'\ntrap 'exit 130' INT\nn=0\nwhile [ $n -lt 100 ]; do sleep 0.05; n=$((n+1)); done\ntrap - INT\n", rec) + rest
}

// commandHangs says the x86_64 runner's fake Bazel holds its test command.
func commandHangs(rec string) bool {
	data, _ := os.ReadFile(filepath.Join(rec, "x86_64.order"))
	return slices.Contains(strings.Split(string(data), "\n"), "hang")
}

// holdPastTheBound runs one staging push on an x86_64 runner whose selection holds one browser
// test, against a service that queues each probe and runs none, and passes each detection bound
// once the run holds: in its history step, whose base script holds, where history holds; else in
// its part's test command, which the fake Bazel holds, with the set's probe queued.
func holdPastTheBound(t *testing.T, history bool) runner.Result {
	t.Helper()
	fx := newRunFixture(t)
	fx.useREAPI(t, serveREAPI(t, &fakeREAPI{answer: queuedAndHeld}))
	selection := `{"complete": true, "route": "group", "head_sha": "@SHA@", "legs": {"test-arm64": {"1": {"labels": []}}, "test-x86_64": {"1": {"labels": []}}, "test-browser": {"1": {"labels": ["//c:c_test"]}}}}`
	if err := os.WriteFile(filepath.Join(fx.rec, "selection.json"), []byte(selection), 0o600); err != nil {
		t.Fatal(err)
	}
	r := fx.runner(t, "x86_64")
	r.s.DetectBound, r.s.RunBound = detect, backstop
	main := fx.origin.tip(t, "main")
	ref := "automation/merge-bot-run/" + stagingA + "/1"
	var staged string
	held := func(rec string, w *startSignal) bool {
		return commandHangs(rec) && probeState(w, "arch=x86_64", probeQueued)
	}
	if history {
		staged = commitScript(t, fx.origin, ref, main, ".github/scripts/edited-migrations-base.sh", heldBase(t, fx.rec))
		held = func(rec string, _ *startSignal) bool {
			_, err := os.Stat(filepath.Join(rec, "base-held"))
			return err == nil
		}
	} else {
		if err := os.WriteFile(filepath.Join(fx.rec, "hang"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		staged = fx.origin.commit(t, ref, main, map[string]string{"a.txt": "a\n"})
	}
	passWhen(t, r, fx.rec, held, never)
	return start(t, r, testRequest("held", "automation/merge-bot-run", stagingA, 1, staged, main))
}

// runnerDetail is the detail of the run's own check, which says why the runner could not judge it.
func runnerDetail(result runner.Result) string {
	for _, check := range result.Checks {
		if check.ID == "runner" {
			return check.Detail
		}
	}
	return ""
}

// holds reads condition every 10 ms until it holds, and says whether it held before w's watch
// ended.
func holds(w *startSignal, condition func() bool) bool {
	for !condition() {
		select {
		case <-w.done:
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
	return true
}

// probeState says the run's start signal holds state for set's latest probe.
func probeState(w *startSignal, set, state string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.states[set] == state
}

// started says the run has started.
func started(w *startSignal) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started
}

// quietBounds is how many detection bounds passed after the run started with no progress.
func quietBounds(w *startSignal) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.quiet
}

// testCommandStarted says the part's test command of the x86_64 runner has started.
func testCommandStarted(rec string) bool {
	data, _ := os.ReadFile(filepath.Join(rec, "x86_64.order"))
	return slices.Contains(strings.Split(string(data), "\n"), "tests")
}

// cachedResultWritten says the fake bazel wrote the cached test result to the build events.
func cachedResultWritten(rec string) bool {
	_, err := os.Stat(filepath.Join(rec, "cached"))
	return err == nil
}

// 1. A healthy remote action still running past the bound: the probe reaches EXECUTING, and the
// bound, which passes while the run's test command runs, starts the run; the next bound passes
// with no progress, the probe sent again runs too, nothing fires, and the run's verdict waits for
// Bazel.
func TestARunningExecutorIsNoStall(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: executingAndHeld}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, func(rec string, w *startSignal) bool {
		return quietBounds(w) == 0 && probeState(w, "arch=x86_64", probeExecuting) && testCommandStarted(rec)
	}, func(_ string, w *startSignal) bool {
		return quietBounds(w) == 1 && probeState(w, "arch=x86_64", probeExecuting)
	})
	if result.Verdict != runner.Green || !watched || f.probes() != 2 {
		t.Fatalf("the run is %s %q after %d probes, and its test command was released: %t; want green after 2, released at the second probe's EXECUTING", result.Verdict, result.Reason, f.probes(), watched)
	}
}

// 2. An executor that never starts work: the probe stays QUEUED, no action completes (an action
// Bazel completes in its own process is no progress), and at the bound the run is unavailable:
// no_executor_started:executor_stalled, with the probe's state, queued, as the bound found it. The
// bound passes on the clock here: nothing else can end the run, so the time the run's steps take
// moves only when the stop comes.
func TestAnExecutorThatNeverStartsIsStalled(t *testing.T) {
	t.Parallel()
	result, took, _ := probeRun(t, &fakeREAPI{answer: queuedAndHeld}, map[string]string{"a.txt": "a\n"}, nil, nil, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "no_executor_started:executor_stalled" || took < detect || took > detect+30*time.Second {
		t.Fatalf("the run is %s %q after %s, want unavailable no_executor_started:executor_stalled at the %s bound", result.Verdict, result.Reason, took, detect)
	}
	if detail := runnerDetail(result); !strings.HasSuffix(detail, ": arch=x86_64 queued") {
		t.Fatalf("the stalled run says %q, want the probe of arch=x86_64 queued when the bound passed", detail)
	}
}

// The detection bound counts the executor's start from the run's first Bazel command, and bounds
// the history step before it by the same length from the run's request: a history step held past
// the bound ends the run unavailable: history_stalled, naming the bound's time, never blaming the
// executor; the same hold during Bazel's build, with the probe queued, ends it
// no_executor_started:executor_stalled.
func TestAHoldPastTheBoundNamesWhatHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		history bool
		reason  string
	}{
		{"the history step", true, "history_stalled"},
		{"Bazel's build", false, "no_executor_started:executor_stalled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := holdPastTheBound(t, tc.history)
			if result.Verdict != runner.Unavailable || result.Reason != tc.reason {
				t.Fatalf("a hold in %s past the bound made the run %s %q, want unavailable %q", tc.name, result.Verdict, result.Reason, tc.reason)
			}
			if at := result.RequestedAt.Add(detect).UTC().Format(time.RFC3339); tc.history && !strings.Contains(runnerDetail(result), at) {
				t.Fatalf("the run says %q, which names no time of its bound, %s", runnerDetail(result), at)
			}
		})
	}
}

// 3. A wholly cached run: the inotify watch sees the test result the cache gave as soon as Bazel
// writes it, with no bound to pass, and that starts the run and ends the probe, still QUEUED, while
// the test command holds, so no later answer of it can stop the run, and the run is green.
func TestACachedRunIsGreenWhileTheProbeWaits(t *testing.T) {
	t.Parallel()
	var ended atomic.Bool
	f := &fakeREAPI{answer: func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		defer ended.Store(true)
		return queuedAndHeld(set, stream)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, never, func(rec string, w *startSignal) bool {
		return started(w) && ended.Load() && cachedResultWritten(rec)
	}, "actions")
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the cached run is %s %q, and its test command was released: %t; want green, released once the cached result started the run and ended the probe", result.Verdict, result.Reason, watched)
	}
}

// 4. A probe that goes from QUEUED to a successful COMPLETED with no EXECUTING update: the service
// ran work, which starts the run, and nothing fires.
func TestACompletedProbeIsASignal(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
			return err
		}
		return completed(stream, 0)
	}}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, never, func(_ string, w *startSignal) bool {
		return started(w) && probeState(w, "arch=x86_64", probeExecuted)
	})
	if result.Verdict != runner.Green || !watched {
		t.Fatalf("the run is %s %q, and its test command was released: %t; want green, released once the completed probe started the run", result.Verdict, result.Reason, watched)
	}
}

// 5. A probe that completes with a non-zero exit: unavailable: no_executor_started:executor_failed:
// <set>, without waiting for the bound, which never passes here.
func TestAProbeThatFailsIsUnavailable(t *testing.T) {
	t.Parallel()
	result, _, _ := probeRun(t, &fakeREAPI{answer: failing}, map[string]string{"a.txt": "a\n"}, never, never, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "no_executor_started:executor_failed:arch=x86_64" {
		t.Fatalf("the run is %s %q, want unavailable no_executor_started:executor_failed:arch=x86_64 with no bound passed", result.Verdict, result.Reason)
	}
}

// 6. A run whose actions completed and then stop: once no test result comes for the bound, the
// runner probes again. A probe sent again that stays queued fires nothing, and the run is green;
// one the service refuses or fails ends the run unavailable: executor_stopped.
func TestAQuietRunProbesAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		again   func(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error
		verdict runner.Verdict
		reason  string
	}{
		{"a probe that stays queued", queuedAndHeld, runner.Green, ""},
		{"a probe the service refuses", refused, runner.Unavailable, "executor_stopped"},
		{"a probe that fails", failing, runner.Unavailable, "executor_stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeREAPI{answer: inTurn(queuedAndHeld, tc.again)}
			result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, func(rec string, w *startSignal) bool {
				return started(w) && quietBounds(w) == 0 && cachedResultWritten(rec)
			}, func(_ string, w *startSignal) bool {
				return quietBounds(w) == 1 && probeState(w, "arch=x86_64", probeQueued)
			}, "actions")
			if result.Verdict != tc.verdict || result.Reason != tc.reason || f.probes() != 2 {
				t.Fatalf("the run is %s %q after %d probes (released: %t), want %s %q after 2", result.Verdict, result.Reason, f.probes(), watched, tc.verdict, tc.reason)
			}
		})
	}
}

// A scheduler that answers UNAVAILABLE in its first seconds is asked again, with no bound passed:
// the run is green, not no_executor_started:executor_unreachable.
func TestAnUnavailableSchedulerIsAskedAgain(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: inTurn(unavailable, inTurn(unavailable, healthyREAPI().answer))}
	result, _, watched := probeRun(t, f, map[string]string{"a.txt": "a\n"}, never, func(_ string, w *startSignal) bool { return started(w) })
	if result.Verdict != runner.Green || !watched || f.probes() != 3 {
		t.Fatalf("the run is %s %q after %d probes (released: %t), want green after 3", result.Verdict, result.Reason, f.probes(), watched)
	}
}

// A set no worker serves (FAILED_PRECONDITION) is unavailable:
// no_executor_started:executor_refused:<set>, naming the set, while the other sets' probes run;
// never green and never a local run.
func TestASetNoWorkerServesIsRefused(t *testing.T) {
	t.Parallel()
	f := &fakeREAPI{answer: func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if strings.Contains(set, "docker=1") {
			return refused(set, stream)
		}
		return executingAndHeld(set, stream)
	}}
	sets := `[{"arch": "arm64"}, {"arch": "x86_64"}, {"arch": "x86_64", "docker": "1"}]`
	result, _, _ := probeRun(t, f, map[string]string{"bazel/remote/property-sets.json": sets}, never, never, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "no_executor_started:executor_refused:arch=x86_64,docker=1" {
		t.Fatalf("the run is %s %q, want unavailable no_executor_started:executor_refused:arch=x86_64,docker=1", result.Verdict, result.Reason)
	}
}

// A tree whose property-set list names no set of the runner's architecture is refused, naming the
// architecture's set as every other set is named: no_executor_started:executor_refused:arch=<arch>.
func TestATreeThatListsNoSetOfTheArchitectureIsRefused(t *testing.T) {
	t.Parallel()
	result, _, _ := probeRun(t, healthyREAPI(), map[string]string{"bazel/remote/property-sets.json": `[{"arch": "arm64"}]`}, nil, nil, "hang")
	if result.Verdict != runner.Unavailable || result.Reason != "no_executor_started:executor_refused:arch=x86_64" {
		t.Fatalf("the run is %s %q, want unavailable no_executor_started:executor_refused:arch=x86_64", result.Verdict, result.Reason)
	}
}

// A service that refuses the runner's credential (UNAUTHENTICATED) is
// no_executor_started:auth_failed; one that needs the credential its helper gives is reached with it.
func TestTheCredentialHelperIsTheProbesCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, helped string
		verdict      runner.Verdict
		reason       string
	}{
		{"the helper's credential", "Bearer good", runner.Green, ""},
		{"another credential", "Bearer stale", runner.Unavailable, "no_executor_started:auth_failed"},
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

// No connection to the service is unavailable at once: no_executor_started:executor_unreachable.
func TestNoConnectionIsUnreachable(t *testing.T) {
	t.Parallel()
	fx := newRunFixture(t)
	fx.useREAPI(t, closedAddress(t))
	if err := os.WriteFile(filepath.Join(fx.rec, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := fx.runner(t, "arm64")
	r.s.RunBound = backstop
	passWhen(t, r, fx.rec, never, never)
	main := fx.origin.tip(t, "main")
	staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("closed", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Unavailable || result.Reason != "no_executor_started:executor_unreachable" {
		t.Fatalf("the run is %s %q, want unavailable no_executor_started:executor_unreachable", result.Verdict, result.Reason)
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
	unreachable.useREAPI(t, closedAddress(t))
	if health := unreachable.runner(t, "x86_64").Health(context.Background()); health.Probes["arch=x86_64"] != "unreachable" {
		t.Fatalf("health's probes with no service are %v, want arch=x86_64 unreachable", health.Probes)
	}
}

// probeOnce probes the x86_64 default set once, as the health probes it, through the operator's
// file rc, and answers the probe's state.
func probeOnce(t *testing.T, rc string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator.bazelrc")
	if err := os.WriteFile(path, []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Runner{s: Settings{Workdir: t.TempDir(), Bazelrc: path, Arch: "x86_64"}, now: time.Now}
	return r.Health(context.Background()).Probes["arch=x86_64"]
}

// methods is the method of each call, in their order.
func methods(calls []call) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.method)
	}
	return out
}

// The probe reads the operator's file as Bazel reads it for the run's `bazel test --config=remote`:
// a value after a space as after `=`; the lines of common, then of build, then of test, then their
// :remote forms, which --config=remote expands after every plain line; and of two values, the
// later. Each file names the healthy service where Bazel reaches it, and a closed address where
// Bazel reads a value it overrides.
func TestTheProbeReadsTheOperatorsFileAsBazelDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rc string }{
		{"a value after a space", "build:remote --remote_executor grpc://@GOOD@ --remote_instance_name legion\n"},
		{"a config's line above a plain line", "build:remote --remote_executor=grpc://@GOOD@ --remote_instance_name=legion\nbuild --remote_executor=grpc://@BAD@\n"},
		{"test's line above build's", "test --remote_executor=grpc://@GOOD@ --remote_instance_name=legion\nbuild --remote_executor=grpc://@BAD@\n"},
		{"build's line above common's", "build --remote_executor=grpc://@GOOD@ --remote_instance_name=legion\ncommon --remote_executor=grpc://@BAD@\n"},
		{"test:remote's line above build:remote's", "test:remote --remote_executor=grpc://@GOOD@ --remote_instance_name=legion\nbuild:remote --remote_executor=grpc://@BAD@\n"},
		{"a later line of one section", "build:remote --remote_executor=grpc://@BAD@\nbuild:remote --remote_executor=grpc://@GOOD@ --remote_instance_name=legion\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthyREAPI()
			rc := strings.NewReplacer("@GOOD@", serveREAPI(t, f), "@BAD@", closedAddress(t)).Replace(tc.rc)
			if state := probeOnce(t, rc); state != probeExecuted {
				t.Fatalf("the probe through %q is %s, want executed on the service Bazel reaches", rc, state)
			}
			for _, c := range f.taken() {
				if c.name != "legion" {
					t.Fatalf("the probe's %s named the instance %q, want legion", c.method, c.name)
				}
			}
		})
	}
}

// Bazel sends each --remote_header on every call, each --remote_exec_header on its execution calls
// alone, and each --remote_cache_header on its cache calls alone; so does the probe, whose upload
// is a cache call and whose Execute an execution call.
func TestTheProbeSendsEachHeaderWhereBazelSendsIt(t *testing.T) {
	t.Parallel()
	f := healthyREAPI()
	rc := "build:remote --remote_executor=grpc://" + serveREAPI(t, f) + " --remote_header=x-every=1 --remote_exec_header=x-exec=2 --remote_cache_header x-cache=3\n"
	if state := probeOnce(t, rc); state != probeExecuted {
		t.Fatalf("the probe is %s, want executed", state)
	}
	want := map[string]map[string]string{"upload": {"x-every": "1", "x-cache": "3"}, "execute": {"x-every": "1", "x-exec": "2"}}
	got := map[string]map[string]string{}
	for _, c := range f.taken() {
		headers := map[string]string{}
		for name, values := range c.headers {
			if strings.HasPrefix(name, "x-") {
				headers[name] = strings.Join(values, ",")
			}
		}
		got[c.method] = headers
	}
	if !maps.EqualFunc(got, want, maps.Equal[map[string]string, map[string]string]) {
		t.Fatalf("the probe's calls carried the headers %v, want %v", got, want)
	}
}

// Where --remote_cache names another service than the executor, the probe uploads its action to
// that cache, as Bazel uploads an action's inputs, and asks the executor to run it.
func TestTheProbeUploadsToTheCacheTheFileNames(t *testing.T) {
	t.Parallel()
	cache := &fakeREAPI{}
	cacheAddress := serveREAPI(t, cache)
	executor := healthyREAPI()
	executor.cas = cache
	rc := "build:remote --remote_executor=grpc://" + serveREAPI(t, executor) + " --remote_cache=grpc://" + cacheAddress + "\n"
	if state := probeOnce(t, rc); state != probeExecuted {
		t.Fatalf("the probe is %s, want executed", state)
	}
	if got := methods(cache.taken()); !slices.Equal(got, []string{"upload"}) {
		t.Fatalf("the cache took %v, want the upload alone", got)
	}
	if got := methods(executor.taken()); !slices.Equal(got, []string{"execute"}) {
		t.Fatalf("the executor took %v, want the Execute alone", got)
	}
}

// A probe's stream that breaks after the service named the operation (INTERNAL, CANCELLED,
// UNAVAILABLE, or an end with no answer) is resumed with WaitExecution on that name, as Bazel
// resumes it, and the probe goes on from the state it showed: a started run's probe that breaks
// after QUEUED and resumes to EXECUTING and a successful end stops nothing. A stream that breaks
// before the service named an operation is the probe's fault, as it was.
func TestABrokenProbeStreamIsResumed(t *testing.T) {
	t.Parallel()
	resumed := func(stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		if err := stage(stream, repb.ExecutionStage_EXECUTING); err != nil {
			return err
		}
		return completed(stream, 0)
	}
	for _, tc := range []struct {
		name   string
		broken error
	}{
		{"INTERNAL", status.Error(codes.Internal, "the stream broke")},
		{"CANCELLED", status.Error(codes.Canceled, "the stream broke")},
		{"UNAVAILABLE", status.Error(codes.Unavailable, "the stream broke")},
		{"an end with no answer", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeREAPI{answer: inTurn(healthyREAPI().answer, func(_ string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
				if err := stage(stream, repb.ExecutionStage_QUEUED); err != nil {
					return err
				}
				return tc.broken
			}), resume: resumed}
			h := watchSignal(t, serveREAPI(t, f), t.TempDir(), time.Now())
			h.bazelStarts()
			h.next(t)
			h.next(t).pass <- time.Now()
			testwait.Eventually(t, "the probe sent again to end or to stop the run", func() bool {
				w := h.w.Load()
				return h.run.Err() != nil || quietBounds(w) == 1 && probeState(w, "arch=x86_64", probeExecuted)
			})
			if h.run.Err() != nil {
				t.Fatalf("the probe's broken stream stopped the run: %v", context.Cause(h.run))
			}
			if got := methods(f.taken()); !slices.Equal(got, []string{"upload", "execute", "upload", "execute", "wait"}) {
				t.Fatalf("the service took %v, want the second probe resumed with one WaitExecution", got)
			}
		})
	}
	t.Run("a break before the service named the operation", func(t *testing.T) {
		t.Parallel()
		f := &fakeREAPI{answer: inTurn(healthyREAPI().answer, func(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error {
			return status.Error(codes.Internal, "the stream broke")
		}), resume: resumed}
		h := watchSignal(t, serveREAPI(t, f), t.TempDir(), time.Now())
		h.bazelStarts()
		h.next(t)
		h.next(t).pass <- time.Now()
		if cause := h.stopped(t); cause.reason != "executor_stopped" {
			t.Fatalf("the run stopped with %q (%s), want executor_stopped", cause.reason, cause.detail)
		}
		if got := methods(f.taken()); slices.Contains(got, "wait") {
			t.Fatalf("the service took %v, want no WaitExecution of an operation it never named", got)
		}
	})
}

// armed is a detection bound the start signal's watch armed: when it falls, and the channel
// that passes it.
type armed struct {
	at   time.Time
	pass chan time.Time
}

// signalWatchOf is one run's start signal, watched with no run around it: each bound it arms
// passes when the test passes it, and run ends with the cause the watch stops the run with.
type signalWatchOf struct {
	run   context.Context
	p     *pass
	arms  chan armed
	clock atomic.Pointer[time.Time]
	w     atomic.Pointer[startSignal]
}

// watchSignal watches the start signal of a run on an x86_64 runner whose operator's file names
// the service at address, with its build events under temp, from the end of the run's history
// step; the run's clock reads now until the test moves it.
func watchSignal(t *testing.T, address, temp string, now time.Time) *signalWatchOf {
	t.Helper()
	rc := filepath.Join(t.TempDir(), "operator.bazelrc")
	if err := os.WriteFile(rc, []byte("build:remote --remote_executor=grpc://"+address+" --remote_instance_name=legion\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &signalWatchOf{arms: make(chan armed, 64)}
	h.clock.Store(&now)
	r := &Runner{s: Settings{Bazelrc: rc, Arch: "x86_64", DetectBound: 2 * time.Minute}, now: func() time.Time { return *h.clock.Load() }}
	r.detectBound = func(at time.Time, w *startSignal) <-chan time.Time {
		h.w.Store(w)
		pass := make(chan time.Time, 1)
		h.arms <- armed{at: at, pass: pass}
		return pass
	}
	h.p = &pass{r: r, req: runner.Request{Run: "signal"}, temp: temp, checkout: &checkout{dir: t.TempDir()}, requestedAt: now, signal: newStartSignal()}
	run, stop := context.WithCancelCause(context.Background())
	h.run = run
	h.p.watchStart(run, stop)
	t.Cleanup(func() {
		stop(nil)
		testwait.Receive(t, "the end of the start signal's watch", h.p.signal.done)
	})
	return h
}

// bazelStarts tells the watch that the run's first Bazel command starts.
func (h *signalWatchOf) bazelStarts() { h.p.signal.bazelStarts() }

// next is the next bound the watch arms.
func (h *signalWatchOf) next(t *testing.T) armed {
	t.Helper()
	return testwait.Receive(t, "the start signal's watch to arm its detection bound", h.arms)
}

// stopped is the cause with which the watch stopped the run.
func (h *signalWatchOf) stopped(t *testing.T) *noExecutor {
	t.Helper()
	testwait.Receive(t, "the start signal's watch to stop the run", h.run.Done())
	var cause *noExecutor
	if !errors.As(context.Cause(h.run), &cause) {
		t.Fatalf("the run stopped with %v, which is no start signal's cause", context.Cause(h.run))
	}
	return cause
}

// moveTo moves the run's clock to at.
func (h *signalWatchOf) moveTo(at time.Time) { h.clock.Store(&at) }

// writeProgress appends a test result the executor gave to a build event file under temp.
func writeProgress(t *testing.T, temp string) {
	t.Helper()
	path := filepath.Join(temp, "leg", "ordinary", "bep.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"id":{"testResult":{"label":"//c:c_test"}},"testResult":{"status":"PASSED","executionInfo":{"strategy":"remote"}}}` + "\n"); err != nil {
		t.Fatal(err)
	}
}

// The detection bound counts from the run's first Bazel command, not from its request, and after
// the start from the last progress: the first Bazel command arms it, the start arms it at the
// moment the run started, and each test result the executor gives arms it again from that result.
func TestTheBoundCountsFromTheFirstBazelCommandThenFromTheLastProgress(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	f := &fakeREAPI{answer: func(set string, stream grpc.ServerStreamingServer[longrunningpb.Operation]) error {
		select {
		case <-release:
		case <-stream.Context().Done():
			return nil
		}
		return healthyREAPI().answer(set, stream)
	}}
	request := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	temp := t.TempDir()
	h := watchSignal(t, serveREAPI(t, f), temp, request)
	bazel := request.Add(20 * time.Second)
	h.moveTo(bazel)
	h.bazelStarts()
	if first := h.next(t); !first.at.Equal(bazel.Add(2 * time.Minute)) {
		t.Fatalf("the first bound falls at %s, want 2m after the run's first Bazel command at %s", first.at, bazel)
	}
	begun := request.Add(40 * time.Second)
	h.moveTo(begun)
	close(release)
	if quiet := h.next(t); !quiet.at.Equal(begun.Add(2 * time.Minute)) {
		t.Fatalf("the bound after the start falls at %s, want 2m after the start at %s", quiet.at, begun)
	}
	result := begun.Add(90 * time.Second)
	h.moveTo(result)
	writeProgress(t, temp)
	if again := h.next(t); !again.at.Equal(result.Add(2 * time.Minute)) {
		t.Fatalf("the bound after a test result falls at %s, want 2m after the result at %s", again.at, result)
	}
}

// After the start, a probe sent again that reaches no service through a whole bound stops the run,
// executor_stopped; one that reaches the service within the bound, and stays queued, fires nothing.
func TestAProbeThatReachesNoServiceThroughAQuietBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		again   func(string, grpc.ServerStreamingServer[longrunningpb.Operation]) error
		state   string
		stopped bool
	}{
		{"a service that answers UNAVAILABLE", unavailable, probeUnavailable, true},
		{"a service that answers UNAVAILABLE, then queues the probe", inTurn(unavailable, queuedAndHeld), probeQueued, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeREAPI{answer: inTurn(healthyREAPI().answer, tc.again)}
			h := watchSignal(t, serveREAPI(t, f), t.TempDir(), time.Now())
			h.bazelStarts()
			h.next(t)
			first := h.next(t)
			first.pass <- time.Now()
			testwait.Eventually(t, "the probe sent again to show "+tc.state, func() bool {
				w := h.w.Load()
				return quietBounds(w) == 1 && probeState(w, "arch=x86_64", tc.state)
			})
			second := h.next(t)
			if h.run.Err() != nil {
				t.Fatalf("the run stopped before a whole bound passed: %v", context.Cause(h.run))
			}
			second.pass <- time.Now()
			if !tc.stopped {
				h.next(t)
				if h.run.Err() != nil {
					t.Fatalf("a probe that reached the service within the bound stopped the run: %v", context.Cause(h.run))
				}
				return
			}
			if cause := h.stopped(t); cause.reason != "executor_stopped" {
				t.Fatalf("the run stopped with %q (%s), want executor_stopped", cause.reason, cause.detail)
			}
		})
	}
}

// A run whose build events cannot be watched is unavailable: runner_setup:inotify.
func TestABuildEventWatchThatFailsIsTheRunnersOwn(t *testing.T) {
	t.Parallel()
	h := watchSignal(t, serveREAPI(t, healthyREAPI()), filepath.Join(t.TempDir(), "absent"), time.Now())
	if cause := h.stopped(t); cause.reason != "runner_setup:inotify" {
		t.Fatalf("the run stopped with %q (%s), want runner_setup:inotify", cause.reason, cause.detail)
	}
}
