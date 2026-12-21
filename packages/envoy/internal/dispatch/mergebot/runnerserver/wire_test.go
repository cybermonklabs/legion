package runnerserver

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// Each reason of an unavailable run is, on the wire, the string the merge bot reads, made of the
// contract's constants; where the runner's writing of it is shown here, the runner writes that
// string. TestTheVerdict shows the writing of each of Bazel's exits and of a remote environment's
// abort, so their strings alone are held here.
func TestEachUnavailableReasonOnTheWire(t *testing.T) {
	t.Parallel()
	// judged is the verdict and reason the runner writes for in.
	judged := func(in verdictInput) func(*testing.T) (runner.Verdict, string) {
		return func(*testing.T) (runner.Verdict, string) { return verdictOf(in) }
	}
	// stopped is the verdict and reason the runner writes for a run whose start signal, watched
	// against the service at address from the run's first Bazel command, stopped it once the test
	// passed the bounds of pass: true for each armed bound to pass, false for one to leave.
	stopped := func(address func(*testing.T) string, pass ...bool) func(*testing.T) (runner.Verdict, string) {
		return func(t *testing.T) (runner.Verdict, string) {
			h := watchSignal(t, address(t), t.TempDir(), time.Now())
			h.bazelStarts()
			for _, passes := range pass {
				if bound := h.next(t); passes {
					bound.pass <- time.Now()
				}
			}
			return verdictOf(verdictInput{Arches: []string{"x86_64"}, Bound: time.Hour, Unavailable: h.stopped(t).reason})
		}
	}
	served := func(f *fakeREAPI) func(*testing.T) string {
		return func(t *testing.T) string { return serveREAPI(t, f) }
	}
	type wireCase struct {
		name string
		// written is the verdict and reason the runner writes, nil where TestTheVerdict shows it.
		written  func(*testing.T) (runner.Verdict, string)
		wire     string
		contract string
	}
	cases := []wireCase{
		{"a test's remote failure", judged(withCommand(greenInput(), "x86_64/tests", readBazelOutcome(3, eventFile(t, startedEvent, remoteFailureEvent), ""))),
			"bep_remote_failure", runner.ReasonBEPRemoteFailure},
		{"an abort for a remote environment failure", nil, "bep_remote_environment_failure", runner.ReasonBEPRemoteEnvironmentFailure},
		{"an abort for out of memory", judged(withCommand(greenInput(), "x86_64/tests", readBazelOutcome(33, eventFile(t, startedEvent, outOfMemoryAbort), ""))),
			"bep_out_of_memory", runner.ReasonBEPOutOfMemory},
		{"a command Bazel refused before its build started", judged(withCommand(greenInput(), "x86_64/selection", readBazelOutcome(2, filepath.Join(t.TempDir(), "bep.json"), unknownOption))),
			"bazel_not_started:--remote_timeoutt=120s", runner.ReasonBazelNotStarted + ":--remote_timeoutt=120s"},
		{"a run past its bound", judged(func() verdictInput {
			in := greenInput()
			in.Elapsed = in.Bound + time.Second
			return in
		}()), "run_bound", runner.ReasonRunBound},
		{"a run its runner lost", func(t *testing.T) (runner.Verdict, string) {
			s := apiSettings(t)
			r, release := heldRunner(t, s)
			defer close(release)
			if _, _, err := r.Start(requestA()); err != nil {
				t.Fatal(err)
			}
			result, _ := openRunner(t, s).Result(requestA().Run)
			return result.Verdict, result.Reason
		}, "runner_lost", runner.ReasonRunnerLost},
		{"a history step past the bound", func(t *testing.T) (runner.Verdict, string) {
			result := holdPastTheBound(t, true)
			return result.Verdict, result.Reason
		}, "history_stalled", runner.ReasonHistoryStalled},
		{"a started run whose executor stopped", stopped(served(&fakeREAPI{answer: inTurn(healthyREAPI().answer, refused)}), false, true),
			"executor_stopped", runner.ReasonExecutorStopped},
		{"no worker took the probe", stopped(served(&fakeREAPI{answer: queuedAndHeld}), true),
			"no_executor_started:executor_stalled", runner.ReasonNoExecutorStarted + ":" + runner.ExecutorStalled},
		{"no worker serves the set", stopped(served(&fakeREAPI{answer: refused})),
			"no_executor_started:executor_refused:arch=x86_64", runner.ReasonNoExecutorStarted + ":" + runner.ExecutorRefused + ":arch=x86_64"},
		{"the probe failed", stopped(served(&fakeREAPI{answer: failing})),
			"no_executor_started:executor_failed:arch=x86_64", runner.ReasonNoExecutorStarted + ":" + runner.ExecutorFailed + ":arch=x86_64"},
		{"the service refused the credential", stopped(served(&fakeREAPI{answer: executingAndHeld, token: "Bearer good"})),
			"no_executor_started:auth_failed", runner.ReasonNoExecutorStarted + ":" + runner.AuthFailed},
		{"no connection to the service", stopped(closedAddress),
			"no_executor_started:executor_unreachable", runner.ReasonNoExecutorStarted + ":" + runner.ExecutorUnreachable},
		{"the run's build events cannot be watched", func(t *testing.T) (runner.Verdict, string) {
			h := watchSignal(t, serveREAPI(t, healthyREAPI()), filepath.Join(t.TempDir(), "absent"), time.Now())
			return verdictOf(verdictInput{Arches: []string{"x86_64"}, Bound: time.Hour, Unavailable: h.stopped(t).reason})
		}, "runner_setup:inotify", runner.ReasonRunnerSetup + ":inotify"},
	}
	for _, exit := range []int{32, 33, 34, 36, 37, 38, 39, 45} {
		cases = append(cases, wireCase{fmt.Sprintf("Bazel's exit %d", exit), nil, fmt.Sprintf("bazel_exit_%d", exit), fmt.Sprintf("%s_%d", runner.ReasonBazelExit, exit)})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.contract != tc.wire {
				t.Fatalf("the contract's constants make %q, want the wire's %q", tc.contract, tc.wire)
			}
			if tc.written == nil {
				return
			}
			if verdict, reason := tc.written(t); verdict != runner.Unavailable || reason != tc.wire {
				t.Fatalf("the runner writes %s %q, want unavailable %q", verdict, reason, tc.wire)
			}
		})
	}
}
