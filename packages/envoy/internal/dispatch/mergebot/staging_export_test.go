package mergebot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// StagingStepForTest exercises one staging step without the outer outcome rate claim.
func StagingStepForTest(ctx context.Context, b *Bot, repo string) { b.stageStep(ctx, repo) }

func StagingEvaluationForTest(b *Bot, repo string, snapshot mergewindow.Snapshot, evaluation mergewindow.Evaluation) {
	b.init()
	b.latest[repo] = evaluated{snapshot: snapshot, evaluation: evaluation}
}

func RecordGroupForTest(ctx context.Context, b *Bot, repo string) bool {
	b.init()
	return b.recordGroup(ctx, repo, b.latest[repo])
}

func ExpireStagingRefusalLogForTest(b *Bot, repo, permission string) {
	b.stagingLogs.mu.Lock()
	defer b.stagingLogs.mu.Unlock()
	b.stagingLogs.refused[repo+"\x00"+permission] = time.Now().Add(-time.Hour)
}

func TestMergeBotStagingSplitsAtTheNearestWholeUnitBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []Member
		want    [][]int
	}{
		{"stacked_pair", []Member{{Number: 1}, {Number: 2, Lower: 1}, {Number: 3}, {Number: 4}}, [][]int{{1, 2}, {3, 4}}},
		{"earlier_tie", []Member{{Number: 1}, {Number: 2}, {Number: 3}}, [][]int{{1}, {2, 3}}},
		{"chain_of_three", []Member{{Number: 1}, {Number: 2, Lower: 1}, {Number: 3, Lower: 2}, {Number: 4}}, [][]int{{1, 2, 3}, {4}}},
		{"one_unit", []Member{{Number: 1}, {Number: 2, Lower: 1}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := splitStaging(tc.members); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("split = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestMergeBotStagingTokenRefusalLogsOncePerRepositoryPerHour(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	b := Bot{Log: slog.New(slog.NewTextHandler(&logs, nil))}
	for range 3 {
		b.logTokenRefusal("acme/widgets", "Contents: write", errors.New("refused"))
	}
	b.logTokenRefusal("acme/other", "Contents: write", errors.New("refused"))
	if got := strings.Count(logs.String(), "Contents: write"); got != 2 {
		t.Fatalf("permission logs = %d: %s", got, logs.String())
	}
	ExpireStagingRefusalLogForTest(&b, "acme/widgets", "Contents: write")
	b.logTokenRefusal("acme/widgets", "Contents: write", errors.New("refused"))
	if got := strings.Count(logs.String(), "Contents: write"); got != 3 {
		t.Fatalf("expired permission log = %d: %s", got, logs.String())
	}
	// Each permission keeps its own hour: a logged Contents refusal does not hide an Actions one.
	for range 2 {
		b.logTokenRefusal("acme/widgets", "Actions: write", errors.New("refused"))
	}
	if got := strings.Count(logs.String(), "Actions: write"); got != 1 {
		t.Fatalf("actions permission logs = %d: %s", got, logs.String())
	}
}

func TestMergeBotStagingRetryRecordErrorsLogOncePerStaging(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	b := Bot{Log: slog.New(slog.NewTextHandler(&logs, nil))}
	s := Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7())}
	for range 3 {
		b.logRetryError(s, errors.New("unreadable"))
	}
	s.ID = uuid.Must(uuid.NewV7())
	b.logRetryError(s, errors.New("unreadable"))
	if got := strings.Count(logs.String(), "retry record"); got != 2 {
		t.Fatalf("retry error logs = %d: %s", got, logs.String())
	}
}

// A run without ci-ok, or whose ci-ok did not run at the staging head, is incomplete: it cannot
// reach cause-based landing. The run's own private-names decides nothing either way.
func TestMergeBotStagingMissingGatesCannotBecomeAnUnrelatedFailureLanding(t *testing.T) {
	t.Parallel()
	for _, jobs := range [][]RunJob{
		{{Name: PrivateNamesCheck, Status: "completed", Conclusion: "success"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "other", Status: "completed", Conclusion: "failure"}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure"}},
		{{Name: CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "skipped"}, {Name: PrivateNamesCheck, Status: "completed", Conclusion: "failure"}},
	} {
		if got := judgeRun(jobs, "sha"); got != RunIncomplete {
			t.Fatalf("missing mandatory work can reach cause-based landing: %s", got)
		}
	}
	// The control: ci-ok at the head decides, and a failed private-names beside it does not.
	if got := judgeRun([]RunJob{{Name: CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "success"},
		{Name: PrivateNamesCheck, Status: "completed", Conclusion: "failure"}}, "sha"); got != RunGreen {
		t.Fatalf("a green ci-ok beside a failed private-names = %s, want green", got)
	}
}

type stagingRequestTestTokens struct{}

func (stagingRequestTestTokens) StagingAccess(context.Context, string, bool) (StagingAccess, error) {
	return StagingAccess{Token: "contents-write"}, nil
}

func TestMergeBotStagingRequestRejectsMissingLower(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []Member
		ok      bool
		below   []string
	}{
		{"root", []Member{{Number: 1, Head: "one"}}, true, []string{""}},
		{"whole_chain", []Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two", Lower: 1}}, true, []string{"", "one"}},
		{"missing_lower", []Member{{Number: 2, Head: "two", Lower: 1}}, false, nil},
		{"missing_lower_head", []Member{{Number: 1}, {Number: 2, Head: "two", Lower: 1}}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Bot{Tokens: stagingRequestTestTokens{}, StagingGitHub: memberChanges{}}
			request, ok := b.stagingRequest(t.Context(), Staging{Repo: "acme/widgets", BaseSHA: "base", Members: tc.members})
			if ok != tc.ok {
				t.Fatalf("staging request accepted=%t, want %t: %+v", ok, tc.ok, request)
			}
			if ok {
				below := make([]string, len(request.Members))
				for i, member := range request.Members {
					below[i] = member.Below
				}
				if !reflect.DeepEqual(below, tc.below) {
					t.Fatalf("lower heads=%v, want %v", below, tc.below)
				}
			}
		})
	}
}

func TestJudgeRunReadsTheStagingGates(t *testing.T) {
	job := func(name, conclusion string) RunJob {
		return RunJob{Name: name, HeadSHA: "sha", Status: "completed", Conclusion: conclusion}
	}
	at := func(head string) RunJob {
		j := job(CIOKCheck, "success")
		j.HeadSHA = head
		return j
	}
	for _, tc := range []struct {
		name string
		jobs []RunJob
		want RunState
	}{
		{"push run gates", []RunJob{job(CIOKCheck, "success"), job(PrivateNamesCheck, "success"), job("test-arm64 (1)", "success")}, RunGreen},
		{"ci-ok alone", []RunJob{job(CIOKCheck, "success")}, RunGreen},
		{"failed private names", []RunJob{job(CIOKCheck, "success"), job(PrivateNamesCheck, "failure")}, RunGreen},
		{"failed selection relay", []RunJob{job(CIOKCheck, "success"), job("selection-report", "failure")}, RunGreen},
		{"unfinished selection relay", []RunJob{job(CIOKCheck, "success"), {Name: "selection-report", Status: "in_progress"}}, RunIncomplete},
		{"failed ci-ok", []RunJob{job(CIOKCheck, "failure"), job(PrivateNamesCheck, "success")}, RunRed},
		{"dispatch gates", []RunJob{job("ci-ok (dispatch)", "success"), job("private-names (dispatch)", "success")}, RunIncomplete},
		{"push-mode gates", []RunJob{job("ci-ok (staging)", "success"), job("private-names (staging)", "success")}, RunIncomplete},
		{"ci-ok at another head", []RunJob{at("other"), job(PrivateNamesCheck, "success")}, RunIncomplete},
		{"ci-ok with no head", []RunJob{at(""), job(PrivateNamesCheck, "success")}, RunIncomplete},
		{"two ci-ok jobs", []RunJob{job(CIOKCheck, "success"), job(CIOKCheck, "success")}, RunIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := stagingJobViews(tc.jobs, "sha"); got != tc.want {
				t.Fatalf("judgeRun = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestStagingRecoveryIgnoresSelectionRelaySetupFailure(t *testing.T) {
	jobs := []RunJob{{Name: CIOKCheck, Status: "completed", Conclusion: "success"},
		{Name: "selection-report", CheckRunID: 7, Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}}
	failures := []FailedJob{{Name: "selection-report", CheckRunID: 7, SetupOnly: true}}
	jobs, _ = stagingJobViews(jobs, "sha")
	if got := recoveryOf(jobs, failures); got.Restart || len(got.Works) != 0 {
		t.Fatalf("selection relay alone requested recovery: %+v", got)
	}
	jobs = append(jobs, RunJob{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"})
	if got := recoveryOf(jobs, failures); !got.Restart || !reflect.DeepEqual(got.Works, []string{"test-arm64 (1)"}) {
		t.Fatalf("selection relay changed recovery for a cancelled test: %+v", got)
	}
}

func TestStagingSetupRecognizesGraphCIStepIdentities(t *testing.T) {
	for _, name := range []string{
		"Download this run's selection", "Pull the test container images",
		"Run ./.github/actions/install-model-tools",
		"Run ./.github/actions/install-tmux", "Run ./.github/actions/install-zsh",
		"Run docker/setup-buildx-action",
		"Give the worker image build its restored tar cache",
		"Set up Bazel", "Generate en_US.UTF-8 where the runner lacks it",
	} {
		if !StagingSetupStep(name) {
			t.Errorf("setup identity %q not recognized", name)
		}
	}
	for _, name := range []string{"Validate this leg's selection", "Prepare this leg's tests", "Run this leg's ordinary bazel test", "Judge this leg"} {
		if StagingSetupStep(name) {
			t.Errorf("member-controlled step %q recognized as setup", name)
		}
	}
}
