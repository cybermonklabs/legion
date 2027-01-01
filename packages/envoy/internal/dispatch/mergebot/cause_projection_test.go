package mergebot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// FailedTargetsFromBEP keeps labels for failed tests or failed target builds.
// Without source inputs, the labels cannot name a member or clear the group.
func FailedTargetsFromBEP(r io.Reader) (*FailedTargetsFile, error) {
	stream, err := ReadBazelFailureStream(r)
	if err != nil {
		return nil, err
	}
	return stream.File, nil
}

func TestRunCauseProjectionPreservesMetadataAndNeverMutatesInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		cause     Cause
		verdict   string
		decision  CauseVerdict
		named     []int
		tests     []string
		cancelled bool
	}{
		{name: "leaves", cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{3}}, {Label: "//a:test", Members: []int{1}}, {Label: "//a:test", Members: []int{1}}}}, verdict: "leaves", decision: CauseLeaves, named: []int{1, 3}, tests: []string{"//a:test", "//z:test"}},
		{name: "splits", cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{4, 2, 4}}, {Label: "//a:test", Members: []int{2, 3}}}}, verdict: "splits", decision: CauseSplits, named: []int{2, 3, 4}, tests: []string{"//a:test", "//z:test"}, cancelled: true},
		{name: "unknown_with_known_partial_targets", cause: Cause{Unknown: "another job has no metadata", Complete: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{2}}, {Label: "//a:test", Members: []int{1}}}}, verdict: "unknown", decision: CauseSplits, tests: []string{"//a:test", "//z:test"}},
		{name: "unrelated", cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "lands", decision: CauseLands, tests: []string{"//outside:test"}},
		{name: "cancelled_unrelated", cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "runs_again", decision: CauseRunsAgain, tests: []string{"//outside:test"}, cancelled: true},
		{name: "incomplete_unrelated", cause: Cause{Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "splits", decision: CauseSplits, tests: []string{"//outside:test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := RunCause{Repo: "acme/widgets", Run: 42, Attempt: 1, GroupSHA: "recorded-sha", At: time.Now().UTC(), Verdict: "old", Named: []int{99}, Tests: []string{"old"}, Cancelled: !tc.cancelled}
			beforeMetadata, err := json.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
			beforeCause, err := json.Marshal(tc.cause)
			if err != nil {
				t.Fatal(err)
			}
			got, decision := runCauseOf(metadata, tc.cause)
			if decision != tc.decision {
				t.Fatalf("typed decision=%s, want %s", decision, tc.decision)
			}
			if got.Repo != metadata.Repo || got.Run != 42 || got.Attempt != 1 || got.GroupSHA != "recorded-sha" || !got.At.Equal(metadata.At) {
				t.Fatalf("projection changed caller metadata: %+v", got)
			}
			if got.Verdict != tc.verdict || !reflect.DeepEqual(got.Named, tc.named) || !reflect.DeepEqual(got.Tests, tc.tests) || got.Cancelled != tc.cancelled {
				t.Fatalf("cause projection = %+v", got)
			}
			afterMetadata, err := json.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
			afterCause, err := json.Marshal(tc.cause)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeMetadata, afterMetadata) || !bytes.Equal(beforeCause, afterCause) {
				t.Fatal("projection mutated caller metadata or the cause")
			}
		})
	}
}

const (
	bazelBuildFailureStart = `{"id":{"started":{}},"started":{"uuid":"invocation-1","command":"build"}}
`
	bazelFailedCompletion = `{"id":{"targetCompleted":{"label":"//:uses_bad","configuration":{"id":"k8"}}},"children":[{"actionCompleted":{"label":"//:bad","primaryOutput":"bad.out"}}],"completed":{"failureDetail":{"message":"compile failed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}}}
`
	bazelBuildFailureFinish = `{"id":{"buildFinished":{}},"children":[{"buildMetrics":{}}],"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}
`
	bazelLastEvent = `{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}
`
)

func TestFailedTargetsFromBEPBuildFailure(t *testing.T) {
	t.Parallel()
	const otherEvents = `{"id":{"actionCompleted":{"label":"//:bad","primaryOutput":"bad.out"}},"action":{"exitCode":1}}
{"id":{"targetConfigured":{"label":"//:configured"}},"configured":{"targetKind":"genrule rule"}}
{"id":{"targetCompleted":{"label":"//:no_payload","configuration":{"id":"k8"}}}}
{"id":{"targetCompleted":{"label":"//:aspect_only","aspect":"validation","configuration":{"id":"k8"}}},"completed":{"success":false}}
{"id":{"targetCompleted":{"label":"//:skipped","configuration":{"id":"k8"}}},"aborted":{"reason":"SKIPPED"}}
{"id":{"targetCompleted":{"label":"//:passed","configuration":{"id":"k8"}}},"completed":{"success":true}}
{"id":{"targetCompleted":{"label":"//:uses_bad","configuration":{"id":"other"}}},"completed":{"success":true}}
`
	const end = bazelBuildFailureFinish + bazelLastEvent
	testStart := strings.Replace(bazelBuildFailureStart, `"build"`, `"test"`, 1)
	for _, tc := range []struct {
		name, stream string
		wantLabel    bool
		wantCut      bool
	}{
		{name: "build", stream: bazelBuildFailureStart + bazelFailedCompletion + otherEvents + end, wantLabel: true},
		{name: "test without summaries", stream: testStart + bazelFailedCompletion + otherEvents + end, wantLabel: true},
		{name: "no failed target completion", stream: bazelBuildFailureStart + otherEvents + end},
		{name: "aborted target only", stream: bazelBuildFailureStart + `{"id":{"targetCompleted":{"label":"//:uses_bad"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}` + "\n" + end},
		{name: "aborted work does not erase a known failure", stream: bazelBuildFailureStart + bazelFailedCompletion + `{"id":{"targetCompleted":{"label":"//:unfinished"}},"aborted":{"reason":"INCOMPLETE"}}` + "\n" + end, wantLabel: true},
		{name: "different command", stream: strings.Replace(testStart, `"test"`, `"run"`, 1) + bazelFailedCompletion + end},
		{name: "finished interruption", stream: bazelBuildFailureStart + bazelFailedCompletion + `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"INTERRUPTED","code":8}},"lastMessage":true}`},
		{name: "cut before last event", stream: testStart + bazelFailedCompletion + bazelBuildFailureFinish, wantCut: true},
		{name: "cut inside completion", stream: testStart + strings.TrimSuffix(bazelFailedCompletion, "}}\n"), wantCut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := FailedTargetsFromBEP(strings.NewReader(tc.stream))
			if tc.wantCut {
				if !errors.Is(err, runner.ErrIncompleteBazelBEP) || file != nil {
					t.Fatalf("cut stream returned file=%+v, error=%v; want incomplete stream with no file", file, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want *FailedTargetsFile
			if tc.wantLabel {
				want = &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true, Targets: []FailedTarget{{
					Label: "//:uses_bad", Status: "FAILED_TO_BUILD", Class: "spawn.NON_ZERO_EXIT", Exit: 1, Log: "compile failed",
				}}}
			}
			if !reflect.DeepEqual(file, want) {
				t.Fatalf("failed-target file = %+v; want %+v", file, want)
			}
		})
	}
}

func TestFailedTargetsFromBEPDoesNotKeepASignalForAPassedTest(t *testing.T) {
	t.Parallel()
	const attempts = `{"id":{"testResult":{"label":"//:retried_test","configuration":{"id":"k8"},"attempt":1}},"testResult":{"status":"FAILED","executionInfo":{"exitCode":137}}}
{"id":{"testResult":{"label":"//:retried_test","configuration":{"id":"k8"},"attempt":2}},"testResult":{"status":"PASSED","executionInfo":{"exitCode":0}}}
{"id":{"testSummary":{"label":"//:retried_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"PASSED"}}
{"id":{"testSummary":{"label":"//:other_failed_test"}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}
`
	testStart := strings.Replace(bazelBuildFailureStart, `"build"`, `"test"`, 1)
	file, err := FailedTargetsFromBEP(strings.NewReader(testStart + attempts))
	want := []FailedTarget{{Label: "//:other_failed_test", Status: "FAILED"}}
	if err != nil || file == nil || !reflect.DeepEqual(file.Targets, want) {
		t.Fatalf("failed-target file = %+v, error = %v; want only %+v, without the passed test or its signal", file, err, want)
	}
}

func TestFailedTargetsFromBEPRetainsUnrecoveredConfiguredSignals(t *testing.T) {
	t.Parallel()
	const killed = `{"id":{"testResult":{"label":"//:signalled_test","configuration":{"id":"k8"}}},"testResult":{"status":"FAILED","executionInfo":{"exitCode":137}}}
`
	const testStart = `{"id":{"started":{}},"started":{"command":"test"}}
`
	for _, tc := range []struct {
		name, summary string
	}{
		{"a different configuration passed", `{"id":{"testSummary":{"label":"//:signalled_test","configuration":{"id":"arm64"}}},"testSummary":{"overallStatus":"PASSED"}}`},
		{"the signalled configuration has an incomplete summary", `{"id":{"testSummary":{"label":"//:signalled_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"INCOMPLETE"}}`},
		{"the passing summary does not identify a configuration", `{"id":{"testSummary":{"label":"//:signalled_test"}},"testSummary":{"overallStatus":"PASSED"}}`},
		{"the signalled configuration has no status", `{"id":{"testSummary":{"label":"//:signalled_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"NO_STATUS"}}`},
		{"the signalled configuration has a remote failure", `{"id":{"testSummary":{"label":"//:signalled_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"REMOTE_FAILURE"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := FailedTargetsFromBEP(strings.NewReader(testStart + killed + tc.summary + "\n" + bazelFailedCompletion + bazelBuildFailureFinish + bazelLastEvent))
			if err != nil || file == nil {
				t.Fatalf("failed-target file = %+v, error = %v", file, err)
			}
			file.OOMKills = &OOMKills{Machine: new(0)}
			cause := FindCause([]FailedJob{{Evidence: FailedTargetEvidence{File: file}}}, nil)
			if !strings.Contains(cause.Unknown, "exit 137") || len(cause.Targets) != 2 ||
				cause.Targets[0].Label != "//:signalled_test" || cause.Targets[1].Label != "//:uses_bad" {
				t.Fatalf("want unknown with both targets and the recorded signal, got %+v", cause)
			}
		})
	}
}

func TestBazelBuildFailureDetailsPreserveUnknownCauses(t *testing.T) {
	t.Parallel()
	const killed = `{"id":{"targetCompleted":{"label":"//:uses_bad","configuration":{"id":"other"}}},"completed":{"failureDetail":{"message":"compiler killed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":137}}}}
`
	const undisclosed = `{"id":{"targetCompleted":{"label":"//:uses_bad"}},"completed":{}}
`
	const workerFailure = `{"id":{"targetCompleted":{"label":"//:uses_bad"}},"completed":{"failureDetail":{"message":"worker never responded","worker":{"code":"NO_RESPONSE"}}}}
`
	for _, tc := range []struct {
		name, events, unknown string
	}{
		{"signalled action", killed, "exit 137"},
		{"no detail", undisclosed, "no failure class"},
		{"worker failure", workerFailure, "worker.NO_RESPONSE"},
		{"a second configuration reports infrastructure", bazelFailedCompletion + killed, "exit 137"},
		{"a second configuration does not erase infrastructure", killed + bazelFailedCompletion, "exit 137"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := FailedTargetsFromBEP(strings.NewReader(bazelBuildFailureStart + tc.events + bazelBuildFailureFinish + bazelLastEvent))
			if err != nil || file == nil || len(file.Targets) != 1 {
				t.Fatalf("need one retained target: %+v, %v", file, err)
			}
			cause := FindCause([]FailedJob{{Evidence: FailedTargetEvidence{File: file}}}, nil)
			if !strings.Contains(cause.Unknown, tc.unknown) || len(cause.Targets) != 1 || cause.Targets[0].Label != "//:uses_bad" {
				t.Fatalf("want unknown with %q and the target label, got %+v", tc.unknown, cause)
			}
		})
	}
}

type bazelRunFailures struct {
	GitHubReads
	failures RunFailures
}

func (r bazelRunFailures) FailedTargets(context.Context, string, GroupRun) (RunFailures, error) {
	return r.failures, nil
}

func TestBazelBuildFailureRunCauseMatchesStaging(t *testing.T) {
	t.Parallel()
	const stream = bazelBuildFailureStart + bazelFailedCompletion + bazelBuildFailureFinish
	for _, tc := range []struct {
		name, stream string
		verdict      string
		targets      []CauseTarget
		tests        []string
	}{
		{name: "complete", stream: stream + bazelLastEvent, verdict: "splits", targets: []CauseTarget{{Label: "//:uses_bad", Status: "FAILED_TO_BUILD", Log: "compile failed"}}, tests: []string{"//:uses_bad"}},
		{name: "cut after finish", stream: stream, verdict: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := FailedTargetsFromBEP(strings.NewReader(tc.stream))
			if tc.verdict == "unknown" {
				if !errors.Is(err, runner.ErrIncompleteBazelBEP) || file != nil {
					t.Fatalf("cut stream returned file=%+v, error=%v; want incomplete stream with no file", file, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if file != nil {
				file.OOMKills = &OOMKills{Machine: new(0)}
			}
			reads := bazelRunFailures{failures: RunFailures{Jobs: []FailedJob{{
				Name: CICheck, Evidence: FailedTargetEvidence{File: file},
			}}}}
			b := Bot{GitHub: reads}
			state := outcomeState{failures: map[runKey]RunFailures{}, budget: outcomeReadBudget{left: 1}}
			run := GroupRun{ID: 42, Attempt: 1}
			members := []QueueEntry{{Number: 1, Head: "head"}}
			queued, err := b.cause(t.Context(), "acme/widgets", run, members, &state)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := stagingCauseOf(t.Context(), reads, "acme/widgets", run, members, &causeCache{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, cause := range []Cause{queued, staged} {
				if (cause.Unknown != "") != (tc.verdict == "unknown") || !reflect.DeepEqual(cause.Targets, tc.targets) {
					t.Fatalf("cause = %+v; want %s with targets %+v", cause, tc.verdict, tc.targets)
				}
				if tc.verdict != "unknown" && cause.Complete {
					t.Fatalf("cause = %+v; labels without source inputs are incomplete", cause)
				}
				record, decision := runCauseOf(RunCause{}, cause)
				if decision != CauseSplits || record.Verdict != tc.verdict || len(record.Named) != 0 || !reflect.DeepEqual(record.Tests, tc.tests) || record.Cancelled {
					t.Fatalf("cause record = %+v (decision %q); want %s, tests %v, no named members or cancellation and no retry", record, decision, tc.verdict, tc.tests)
				}
			}
		})
	}
}

func TestBaseDispatchRequiresReadableNonExecutionInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		inputs   string
		eligible bool
	}{
		{`{}`, true},
		{`{"request_id":"r","migration-base":"previous","fresh":false,"daily-comparison":"false","job":"","two-builds-previous":""}`, true},
		{`{"fresh":true}`, false},
		{`{"fresh":"true"}`, false},
		{`{"daily-comparison":true}`, false},
		{`{"job":"ci"}`, false},
		{`{"two-builds-previous":"previous"}`, false},
		{`{"job":null}`, false},
		{`{"new-input":false}`, false},
		{``, false},
		{`null`, false},
		{`[]`, false},
	} {
		if got := eligibleMainInputs(json.RawMessage(tc.inputs)); got != tc.eligible {
			t.Errorf("inputs %q: eligible = %t, want %t", tc.inputs, got, tc.eligible)
		}
	}
}
